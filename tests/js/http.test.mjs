/**
 * Tests for resources/js/lib/http.js. No packages needed: run with
 * `node --test tests/js/http.test.mjs` (tests/Feature/HttpHelperTest.php does
 * that as part of the PHP suite when Node is installed).
 *
 * fetch, document and window are stubbed, so nothing touches the network.
 */

import { beforeEach, test } from 'node:test'
import assert from 'node:assert/strict'
import { HttpError, del, get, post } from '../../resources/js/lib/http.js'

let calls
let respond
let csrfMeta

globalThis.window = { location: { href: 'https://klog.test/memories/create?draft=1' } }
globalThis.document = {
    querySelector: (selector) => (selector === 'meta[name="csrf-token"]' ? csrfMeta : null),
}
globalThis.fetch = async (url, init) => {
    calls.push({ url, init })

    return respond()
}

beforeEach(() => {
    calls = []
    csrfMeta = { content: 'token-from-the-meta-tag' }
    respond = () => json(200, { ok: true })
})

function json (status, data) {
    return new Response(JSON.stringify(data), { status, headers: { 'Content-Type': 'application/json' } })
}

function lastCall () {
    return calls.at(-1)
}

test('every request says it is AJAX, carries the CSRF token and sends same-origin cookies', async () => {
    await get('/url-check')
    await post('/uploads/init', { name: 'a.jpg' })
    await del('/uploads/abc')

    assert.deepEqual(calls.map((call) => call.init.method), ['GET', 'POST', 'DELETE'])

    for (const { init } of calls) {
        assert.equal(init.headers['X-Requested-With'], 'XMLHttpRequest')
        assert.equal(init.headers['X-CSRF-TOKEN'], 'token-from-the-meta-tag')
        assert.equal(init.headers.Accept, 'application/json, text/plain, */*')
        assert.equal(init.credentials, 'same-origin')
    }
})

test('a page without the csrf meta tag sends no CSRF header', async () => {
    csrfMeta = null

    await get('/url-check')

    assert.equal('X-CSRF-TOKEN' in lastCall().init.headers, false)
    assert.equal(lastCall().init.headers['X-Requested-With'], 'XMLHttpRequest')
})

test('get() without params leaves the address alone and sends no body', async () => {
    await get('/url-check')

    assert.equal(lastCall().url, '/url-check')
    assert.equal(lastCall().init.body, undefined)
    assert.equal('Content-Type' in lastCall().init.headers, false)
})

test('get() encodes params into the query string and skips null and undefined', async () => {
    await get('/url-check', { params: { url: 'https://example.com/a b?x=1&y=2#top', empty: '', none: null, missing: undefined } })

    const url = new URL(lastCall().url)

    assert.equal(url.origin + url.pathname, 'https://klog.test/url-check')
    assert.deepEqual([...url.searchParams.entries()], [
        ['url', 'https://example.com/a b?x=1&y=2#top'],
        ['empty', ''],
    ])
    assert.equal(url.hash, '')
})

test('get() keeps a query string the address already has', async () => {
    await get('/search?page=2', { params: { q: 'birthday' } })

    assert.equal(lastCall().url, 'https://klog.test/search?page=2&q=birthday')
})

test('post() sends a plain object as JSON', async () => {
    await post('/uploads/init', { original_filename: 'a.jpg', total_chunks: 3 })

    assert.equal(lastCall().init.headers['Content-Type'], 'application/json')
    assert.equal(lastCall().init.body, '{"original_filename":"a.jpg","total_chunks":3}')
})

test('post() passes FormData through untouched, with no Content-Type of its own', async () => {
    const form = new FormData()
    form.append('chunk', new Blob(['hello']), 'chunk.bin')
    form.append('chunk_index', '0')

    await post('/uploads/abc/chunk', form)

    assert.equal(lastCall().init.body, form)
    assert.equal('Content-Type' in lastCall().init.headers, false)
})

test('the AbortSignal is handed to fetch', async () => {
    const controller = new AbortController()

    await get('/url-check', { signal: controller.signal })
    await post('/uploads/init', {}, { signal: controller.signal })
    await del('/uploads/abc', { signal: controller.signal })

    for (const { init } of calls) {
        assert.equal(init.signal, controller.signal)
    }
})

test('a 2xx response resolves with the status and the parsed JSON body', async () => {
    respond = () => json(201, { upload_id: 'abc', total_chunks: 3 })

    assert.deepEqual(await post('/uploads/init', {}), { status: 201, data: { upload_id: 'abc', total_chunks: 3 } })
})

test('an empty or non-JSON body resolves with the text as it is', async () => {
    respond = () => new Response(null, { status: 204 })
    assert.deepEqual(await del('/uploads/abc'), { status: 204, data: '' })

    respond = () => new Response('plain words', { status: 200 })
    assert.deepEqual(await get('/url-check'), { status: 200, data: 'plain words' })
})

test('a response outside 200-299 rejects with an HttpError that carries status and data', async () => {
    respond = () => json(422, { message: 'The file type is not supported.', errors: { mime_type: ['The file type is not supported.'] } })

    await assert.rejects(post('/uploads/init', {}), (error) => {
        assert.ok(error instanceof HttpError)
        assert.ok(error instanceof Error)
        assert.equal(error.name, 'HttpError')
        assert.equal(error.message, 'Request failed with status code 422')
        assert.equal(error.response.status, 422)
        assert.deepEqual(error.response.data.errors, { mime_type: ['The file type is not supported.'] })
        assert.equal(error.response.data.message, 'The file type is not supported.')

        return true
    })
})

test('an HTML error page rejects with the text as data', async () => {
    for (const status of [302, 304, 401, 404, 413, 419, 500, 503]) {
        respond = () => new Response(status === 304 ? null : '<h1>Page Expired</h1>', { status })

        await assert.rejects(get('/url-check'), (error) => {
            assert.equal(error.name, 'HttpError')
            assert.equal(error.response.status, status)
            assert.equal(error.response.data, status === 304 ? '' : '<h1>Page Expired</h1>')

            return true
        })
    }
})

test('a cancelled request rejects with the AbortError itself, which callers treat as cancelled', async () => {
    const aborted = new DOMException('This operation was aborted', 'AbortError')
    respond = () => { throw aborted }

    await assert.rejects(get('/url-check'), (error) => {
        assert.equal(error, aborted)
        assert.equal(error.name, 'AbortError')
        assert.equal(error.response, undefined)

        return true
    })
})

test('a network failure rejects with the TypeError itself, which has no response', async () => {
    const failed = new TypeError('Failed to fetch')
    respond = () => { throw failed }

    await assert.rejects(post('/uploads/abc/chunk', new FormData()), (error) => {
        assert.equal(error, failed)
        assert.equal(error.response, undefined)

        return true
    })
})
