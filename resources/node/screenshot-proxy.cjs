// A forward proxy that only reaches public addresses, for the headless
// Chromium that screenshots web clippings (App\Services\ScreenshotProxy).
// Chromium is started with --proxy-server pointing here and
// --proxy-bypass-list=<-loopback>, so every request it makes, including
// redirects, meta refreshes, script navigation and subresources, comes
// through here. Each host is resolved here, every address it resolves to must
// be public, and the connection goes to the address that was checked, so a
// DNS answer that changes between the check and the connection can't lead
// inside. Chromium's own checks don't cover top-level navigation, and a PAC
// script is ignored by the headless shell, which is why this is a proxy.
//
// Environment: KLOG_NON_PUBLIC_SUBNETS, a JSON array of the CIDRs to refuse
// (HostValidator::NON_PUBLIC_SUBNETS).
//
// Prints JSON lines: {"port": N} once it listens on 127.0.0.1, then
// {"refused": host, "document": bool} for each request it refuses. A document
// is a plain-http request for a page or frame (Chromium asks for text/html
// only then); a tunnel says nothing of what it carries, so it isn't one.

'use strict'

const dns = require('node:dns')
const http = require('node:http')
const net = require('node:net')

const TIMEOUT_MS = 30_000
const LIFETIME_MS = 600_000
const TYPE = { 4: 'ipv4', 6: 'ipv6' }

const subnets = JSON.parse(process.env.KLOG_NON_PUBLIC_SUBNETS || '[]')
if (!Array.isArray(subnets) || subnets.length === 0) {
    process.stderr.write('KLOG_NON_PUBLIC_SUBNETS must list the subnets to refuse\n')
    process.exit(1)
}

// One list per family: a BlockList that holds ::ffff:0:0/96 matches every
// IPv4 address checked against it.
const refused = { 4: new net.BlockList(), 6: new net.BlockList() }
for (const subnet of subnets) {
    const [address, prefix] = subnet.split('/')
    const family = net.isIP(address)
    refused[family].addSubnet(address, Number(prefix), TYPE[family])
}

function isPublic (address) {
    const family = net.isIP(address)

    return family !== 0 && !refused[family].check(address, TYPE[family])
}

// Where to connect for this host, or null to refuse it, as when it doesn't
// resolve: the bare host, and a lookup that answers with only the addresses
// checked here, every one of them public. Node tries each in turn, so one
// unreachable address (IPv6 on a server without it) doesn't fail the rest.
async function publicTarget (host) {
    const bare = host.replace(/^\[|\]$/g, '')

    try {
        const entries = net.isIP(bare) !== 0
            ? [{ address: bare, family: net.isIP(bare) }]
            : await dns.promises.lookup(bare, { all: true, verbatim: true })

        if (entries.length === 0 || !entries.every((entry) => isPublic(entry.address))) {
            return null
        }

        const lookup = (hostname, options, callback) => options.all
            ? callback(null, entries)
            : callback(null, entries[0].address, entries[0].family)

        return { host: bare, lookup, autoSelectFamily: true }
    } catch {
        return null
    }
}

function report (line) {
    process.stdout.write(JSON.stringify(line) + '\n')
}

const server = http.createServer(async (request, response) => {
    let url
    try {
        url = new URL(request.url)
    } catch {
        response.writeHead(400).end()
        return
    }

    const target = url.protocol === 'http:' ? await publicTarget(url.hostname) : null
    if (target === null) {
        report({ refused: url.host, document: /^text\/html/.test(request.headers.accept || '') })
        response.writeHead(403, { 'Content-Type': 'text/plain' }).end('Refused: not a public address')
        return
    }

    const upstream = http.request({
        ...target,
        port: url.port || 80,
        method: request.method,
        path: url.pathname + url.search,
        headers: { ...request.headers, host: url.host },
        timeout: TIMEOUT_MS,
    }, (upstreamResponse) => {
        response.writeHead(upstreamResponse.statusCode, upstreamResponse.headers)
        upstreamResponse.pipe(response)
    })
    upstream.on('timeout', () => upstream.destroy())
    upstream.on('error', () => {
        if (!response.headersSent) {
            response.writeHead(502)
        }
        response.end()
    })
    request.pipe(upstream)
})

server.on('connect', async (request, socket, head) => {
    socket.on('error', () => socket.destroy())

    const separator = request.url.lastIndexOf(':')
    const host = request.url.slice(0, separator)
    const port = Number(request.url.slice(separator + 1))
    const target = separator > 0 && Number.isInteger(port) && port > 0 && port < 65536
        ? await publicTarget(host)
        : null

    if (target === null) {
        report({ refused: request.url, document: false })
        socket.end('HTTP/1.1 403 Forbidden\r\n\r\n')
        return
    }

    const upstream = net.connect({ ...target, port, timeout: TIMEOUT_MS }, () => {
        upstream.setTimeout(0)
        socket.write('HTTP/1.1 200 Connection Established\r\n\r\n')
        upstream.write(head)
        upstream.pipe(socket)
        socket.pipe(upstream)
    })
    upstream.on('timeout', () => upstream.destroy())
    upstream.on('error', () => socket.destroy())
    socket.on('close', () => upstream.destroy())
})

server.listen({ host: '127.0.0.1', port: 0 }, () => {
    report({ port: server.address().port })
})

// Never outlive the capture that started it: exit when the parent is gone,
// and after a fixed lifetime in any case.
const parent = process.ppid
setInterval(() => {
    try {
        process.kill(parent, 0)
    } catch {
        process.exit(0)
    }
}, 2000).unref()
setTimeout(() => process.exit(0), LIFETIME_MS).unref()
