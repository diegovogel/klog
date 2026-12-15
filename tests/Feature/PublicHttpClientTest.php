<?php

use App\Services\HostValidator;
use App\Services\NonPublicUrlException;
use App\Services\PublicHttpClient;
use Illuminate\Support\Facades\File;

/*
 * Real requests through cURL to a local server. public.test resolves nowhere,
 * so it is reached only through the pinned address; 127.0.0.1 is refused.
 */
beforeEach(function () {
    [$this->server, $port, $this->folder] = serveTestScript(<<<'PHP'
        <?php
        $port = $_SERVER['SERVER_PORT'];
        match ($_SERVER['REQUEST_URI']) {
            '/to-inside' => header("Location: http://127.0.0.1:{$port}/secret"),
            '/to-public' => header("Location: http://public.test:{$port}/page"),
            '/page' => print 'public page',
            default => print 'internal secret',
        };
        PHP);
    $this->base = "http://public.test:{$port}";

    $this->mock(HostValidator::class)->shouldReceive('resolvePublic')
        ->andReturnUsing(fn (string $host) => $host === 'public.test' ? ['127.0.0.1'] : null);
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
