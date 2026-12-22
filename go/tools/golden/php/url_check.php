<?php

// url_check.json, for go/internal/netguard and the URL check of go/internal/web.
// "urls" is how the HTTP client reads a URL (Psr7\Uri), "redirects" where a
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

    return ['urls' => $urls, 'redirects' => $pairs, 'responses' => $responses];
});
