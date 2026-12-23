<?php

// url_check.json, for go/internal/netguard and the URL check of go/internal/web.
// "urls" is how the HTTP client reads a URL (Psr7\Uri), "parts" what parse_url
// makes of the awkward ones, "redirects" where a
// Location sends it (UriResolver and the redirect middleware's scheme list),
// and "responses" GET /url-check's body for each sequence of statuses, with
// the requests it sent. No host is looked up and nothing is sent.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\HostValidator;
use App\Services\PublicHttpClient;
use GuzzleHttp\Psr7\Exception\MalformedUriException;
use GuzzleHttp\Psr7\Uri;
use GuzzleHttp\Psr7\UriResolver;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Http\Client\ConnectionException;
use Illuminate\Http\Client\Factory;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Http;

return golden_script(function (): array {
    // psr7 reports schemes it will refuse one day; they are part of the corpus.
    set_error_handler(fn (): bool => true, E_USER_DEPRECATED);

    // What a URI says once read, or why it cannot be.
    $read = function (callable $uri): array {
        try {
            $u = $uri();
        } catch (MalformedUriException) {
            return ['error' => 'malformed'];
        }

        return [
            'url' => golden_str((string) $u),
            'scheme' => golden_str($u->getScheme()),
            'host' => golden_str($u->getHost()),
            'port' => $u->getPort(),
            'userinfo' => golden_str($u->getUserInfo()),
        ];
    };

    $inputs = [
        'http://example.com', 'https://example.com/', 'HTTP://User:Pw@Example.COM:80/A?B#C', 'https://example.com:443',
        'http://example.com:443', 'http://example.com:08/', 'http://example.com:/', 'http://example.com:0/',
        'http://example.com:65535/', 'http://example.com:65536/', 'http://example.com:99999999/',
        'http://example.com:8a/', 'http://example.com:a/', 'http://example.com:+80/', 'http://example.com: 80/',
        'http://user:p%40ss@h/', 'http://a@b@h/', 'http://@h/', 'http://u:@h/', 'http://:p@h/', 'http://a b:c d@h/',
        'http://h/%7e%zz', 'http://h/a/../b', 'http://h/?%2e=%zz#%', 'http://h/a b?c d#e f', 'http://h/café?é=ü',
        "http://h/a'b\"c<d>e`f{g}|h^i\\j[k]", 'http://h?', 'http://h#', 'http://h?#', 'http://h#?', 'http://h/??##',
        'http://[::1]/', 'http://[::1]:80/', 'https://[2606:4700:4700::1111]:8443/x', 'http://[::1]x/', 'http://[::1]:x/',
        'http://[v1.a]/', 'http://[fe80::1%25lo0]/', 'http://[', 'http://]', 'http://a[b]/', 'http://h h/', 'http://h\\x/',
        'http:///x', 'http://', 'http:/x', 'http:x', 'http:', 'https://.', 'http://%31%32%37.0.0.1/', 'http://pub%2einvalid/',
        'http://bücher.invalid/', 'http://LOCALHOST./', 'http://-a.invalid/', 'http://+a.invalid/', 'http://a_b.invalid/',
        'http://h+i/', 'ftp://h/', 'file:///etc/passwd', 'mailto:a@b.c', 'a:b', 'localhost:80', 'localhost:80/x',
        '//h/x', '////x', ':', ':80', ':80/x', '?q', '#f', '/x:80', '/x', 'x', 'not a url', 'google.com', '', "http://h/\x00",
        "http://h\x00/", "http://h/\xff", "x\xff", "/\xff", '1http://h/', 'ht tp://h/', 'http//h', 'http:\\\\h',
    ];
    // Each edge of parse_url and of what Psr7\Uri does around it.
    $edges = [
        'a:b', 'a:1', '//a:', 'x:/a', '/x', '/', 'a:1/b',
        // Slashes, and a scheme with a character no scheme has.
        '//', '//h', 'a//b', 'x:/', 'x://', 'a_b:', 'a_b:80', 'a_b:x', 'a_b://h', '?a_b:1', '#a_b:1', '//a_b:80/x', '//?a:b',
        '//a_b:x', 'a+b://h', 'a.b-c://h', 'a_:80?q', '_:', '_:?', '_:1', 'a_:x', '// /:0',
        // A port or a path after the colon.
        'a:1', 'a:12345', 'a:123456', 'a:1234567', 'a:12345/x', 'a:x', 'a:1x',
        '//h:', '//h:x', '//h:x/y', '//h:80', '//h:80/x', '//h:65535/x', '//h:65536', '//h:12345/', '//h:123456/',
        '//h:1234567/', ':12345', ':123456', ':1234567', ':1x', 'http://h:000080/', 'http://h:00080/', 'http://h: /',
        'http://h:-0/', 'http://h:-1/', 'http://h:+/',
        // Drive letters and file URLs.
        'file://h/x', 'file:///c:/x', 'file:///c:', 'file:////x', 'file:///abc:/x', 'file:///cd/x', 'FILE:///c:/x',
        'file://', 'file:///',
        // Brackets.
        '[', '[]', '//[', '//[x]:80', 'x://[', 'x://[]', '://[::1]', 'h+.-t://[::1]/', 'http://[a b]', 'http://[!]',
        "http://[\x7f]", 'http://[::1', 'http://[::1/]', 'http://[::1]:80abc', 'http://[::1]:80?x', 'http://[::1]#f',
        'http://[::1]?q', 'http://[::1]:', 'http://[a]]', 'http://a]:80', '//[::1]:80/x',
        // Fragments and queries without a scheme.
        'x#f', 'x?q#f', 'x#f?q', '#', '?', 'x:?q#f', 'http://h/p?q#f', 'http://h/p#f?q',
        // Each scheme's default port, and its neighbours.
        ...array_merge(...array_map(
            fn (array $d): array => ["{$d[0]}://h:{$d[1]}/", "{$d[0]}://h:".($d[1] - 1).'/', "{$d[0]}://h:".($d[1] + 1).'/'],
            [['http', 80], ['https', 443], ['ftp', 21], ['gopher', 70], ['nntp', 119], ['news', 119], ['telnet', 23],
                ['tn3270', 23], ['imap', 143], ['pop', 110], ['ldap', 389]],
        )),
        // What is escaped, decoded or refused.
        'zZ://h/', 'Z9://Z/', 'a-b://h/', 'http://h/_a', 'http://u_:_@h/_', 'http://h/%ff%aF%AF%2f%2F', 'http://h/%g1%1g%',
        'http://h/%a', 'http://a!b/', 'http://a~b/', 'http://a}b/', "http://a\x7fb/", 'http://a%2fb/', 'http://a%20b/',
        'http://a%21b/', 'http://%2Fx/', 'http://a%5cb/', 'http://a%40b/', 'http://a%3ab/',
    ];
    $parsed = array_map(function (string $in): array {
        $p = parse_url($in);

        return ['in' => golden_str($in), 'parts' => $p === false ? null : (object) array_map(
            fn (int|string $v) => is_int($v) ? $v : golden_str($v),
            $p,
        )];
    }, array_values(array_filter(
        // parse_url replaces a control character with "_", and the port leaves
        // it for the host check to refuse.
        $edges,
        fn (string $in): bool => preg_match('/[\x00-\x1f\x7f]/', $in) !== 1,
    )));
    $inputs = [...$inputs, ...$edges];

    $urls = array_map(
        fn (string $in): array => ['in' => golden_str($in)] + $read(fn () => new Uri($in)),
        $inputs,
    );

    $pairs = [];
    foreach (['http://u:p@example.com/a/b/c?q=1#f', 'https://example.com', 'http://example.com:8080/a/', 'http://[2606:4700:4700::1111]/a'] as $base) {
        foreach ([
            'd', './d', '../d', '../../../d', 'd/.', 'd/..', '.', '..', 'a/./b/../c', 'd?x', '?x', '#x', '', '/d', '/./d/../e',
            '//other.invalid/y', '//other.invalid:443/y', '//u@other.invalid', 'http://other.invalid', 'HTTPS://Other.INVALID:443/y',
            'http://other.invalid/a/../b', 'https:/x', 'http:x', 'http://', 'http:///x', '////x', ':80', 'ftp://h/x', 'file:///x',
            'mailto:a@b.c', 'a:b', './a:b', '/café', "a\xffb", "/a\xffb", 'http://h:65536/', 'http://h h/', ' d ', '%2e%2e/x',
            'd;p/../e', '/ok, /ok', 'http://user:pw@other.invalid/', 'http://10.0.0.1/', 'http://[::1]/',
        ] as $location) {
            $case = ['base' => $base, 'location' => golden_str($location)];
            try {
                $to = UriResolver::resolve(new Uri($base), new Uri($location));
                $parts = parse_url((string) $to);
                $case += match (true) {
                    ! in_array($to->getScheme(), ['http', 'https'], true) => ['error' => 'scheme'],
                    ! is_string($parts['host'] ?? null) => ['error' => 'no_host'],
                    default => ['url' => golden_str((string) $to)],
                };
            } catch (MalformedUriException) {
                $case += ['error' => 'malformed'];
            }
            $pairs[] = $case;
        }
    }

    // Everything is public and nothing is looked up.
    app()->instance(HostValidator::class, new class extends HostValidator
    {
        public function resolvePublic(string $host): ?array
        {
            return ['93.184.215.14'];
        }
    });
    app()->instance('middleware.disable', true);
    $kernel = app(Kernel::class);

    $responses = [];
    foreach ([
        [200], [204], [299], [300], [301], [304], [400], [401], [403], [404], [407], [429], [500], [503], ['error'],
        [405, 200], [501, 206], [405, 405], [501, 401], [405, 'error'], [501, 503],
    ] as $sequence) {
        $sent = [];
        $queue = $sequence;
        Http::swap(new Factory);
        app()->forgetInstance(PublicHttpClient::class);
        Http::fake(function ($request) use (&$sent, &$queue) {
            $sent[] = ['method' => $request->method(), 'range' => $request->header('Range')[0] ?? ''];
            $status = array_shift($queue) ?? throw new RuntimeException('more requests than answers');
            if ($status === 'error') {
                throw new ConnectionException('the connection failed');
            }

            return Http::response('', $status);
        });

        $request = Request::create('http://localhost/url-check?url='.rawurlencode('http://site.invalid/'), 'GET');
        $request->headers->set('Accept', 'application/json');
        $response = $kernel->handle($request);
        $kernel->terminate($request, $response);
        if ($response->getStatusCode() !== 200 || $queue !== []) {
            throw new RuntimeException('url-check answered '.$response->getStatusCode().' with '.count($queue).' answers left');
        }
        $responses[] = ['sequence' => $sequence, 'sent' => $sent, 'body' => $response->getContent()];
    }

    restore_error_handler();

    return ['urls' => $urls, 'parts' => $parsed, 'redirects' => $pairs, 'responses' => $responses];
});
