<?php

use App\Services\HostValidator;
use App\Services\NonPublicUrlException;
use App\Services\PublicHttpClient;
use App\Services\ResponseTooLargeException;
use Illuminate\Support\Facades\File;

/*
 * Real requests through cURL to a local server. public.invalid resolves nowhere,
 * so it is reached only through the pinned address; 127.0.0.1 is refused.
 */
beforeEach(function () {
    [$this->server, $port, $this->folder] = serveTestScript(<<<'PHP'
        <?php
        $port = $_SERVER['SERVER_PORT'];
        if (preg_match('~^/(bytes|gzip)/(\d+)$~', $_SERVER['REQUEST_URI'], $sized)) {
            $body = str_repeat('a', (int) $sized[2]);
            if ($sized[1] === 'gzip') {
                header('Content-Encoding: gzip');
                $body = gzencode($body);
            }
            echo $body;

            return;
        }
        if ($_SERVER['REQUEST_URI'] === '/large-redirect') {
            header("Location: http://public.invalid:{$port}/page", true, 302);
            echo str_repeat('a', 2000);

            return;
        }
        match ($_SERVER['REQUEST_URI']) {
            '/to-inside' => header("Location: http://127.0.0.1:{$port}/secret"),
            '/to-public' => header("Location: http://public.invalid:{$port}/page"),
            '/page' => print 'public page',
            default => print 'internal secret',
        };
        PHP);
    $this->base = "http://public.invalid:{$port}";

    $this->mock(HostValidator::class)->shouldReceive('resolvePublic')
        ->andReturnUsing(fn (string $host) => $host === 'public.invalid' ? ['127.0.0.1'] : null);
});

afterEach(function () {
    $this->server->stop(1);
    File::deleteDirectory($this->folder);
});

it('connects to the address it checked', function () {
    expect(app(PublicHttpClient::class)->request()->get($this->base.'/page')->body())->toBe('public page');
});

it('follows a redirect to a public host', function () {
    expect(app(PublicHttpClient::class)->request()->get($this->base.'/to-public')->body())->toBe('public page');
});

it('stops at a redirect to a non-public host, even when the caller turns redirects on', function () {
    expect(fn () => app(PublicHttpClient::class)->request()
        ->withOptions(['allow_redirects' => ['max' => 10]])
        ->get($this->base.'/to-inside'))
        ->toThrow(NonPublicUrlException::class, '127.0.0.1 is not a public host')
        ->and($this->server->getErrorOutput())->not->toContain('/secret');
});

it('tries every address the host resolves to, not only the last', function (array $ips) {
    $this->mock(HostValidator::class)->shouldReceive('resolvePublic')->andReturn($ips);

    expect(app(PublicHttpClient::class)->request()->get($this->base.'/page')->body())->toBe('public page');
})->with([
    'the reachable one first' => [['127.0.0.1', '127.0.0.2']],
    'the reachable one last' => [['127.0.0.2', '127.0.0.1']],
]);

it('ignores a proxy set by the caller', function () {
    expect(app(PublicHttpClient::class)->request()
        ->withOptions(['proxy' => 'http://127.0.0.1:9'])
        ->get($this->base.'/page')->body())->toBe('public page');
});

it('removes a caller\'s stream option, which would drop the pin and the cap', function () {
    $client = app(PublicHttpClient::class)->request(1000)->withOptions(['stream' => true]);

    expect($client->get($this->base.'/page')->body())->toBe('public page')
        ->and(fn () => $client->get($this->base.'/bytes/1001'))->toThrow(ResponseTooLargeException::class);
});

// Its DNS would be asked again: nothing may be sent, whatever it answers.
it('refuses a host cURL cannot pin', function (string $host) {
    $this->mock(HostValidator::class)->shouldReceive('resolvePublic')->andReturn(['203.0.113.7']);
    $url = str_replace('public.invalid', $host, $this->base).'/secret';

    expect(fn () => app(PublicHttpClient::class)->request()->get($url))
        ->toThrow(NonPublicUrlException::class, 'cannot be pinned')
        ->and($this->server->getErrorOutput())->not->toContain('/secret');
})->with(['-a.localhost', '+a.localhost']);

describe('a body size limit', function () {
    it('reads a body of exactly the limit', function () {
        expect(strlen(app(PublicHttpClient::class)->request(1000)->get($this->base.'/bytes/1000')->body()))->toBe(1000);
    });

    it('refuses a longer body, counted after decompression', function (string $path) {
        expect(fn () => app(PublicHttpClient::class)->request(1000)->get($this->base.$path))
            ->toThrow(ResponseTooLargeException::class);
    })->with([
        'one byte over' => '/bytes/1001',
        'small on the wire' => '/gzip/100000',
        'the body of a redirect' => '/large-redirect',
    ]);

    it('counts each request on its own', function () {
        $client = app(PublicHttpClient::class)->request(1000);

        expect(strlen($client->get($this->base.'/bytes/900')->body()))->toBe(900)
            ->and(strlen($client->get($this->base.'/bytes/900')->body()))->toBe(900);
    });
});
