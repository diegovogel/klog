<?php

use App\Services\HostValidator;
use App\Services\NonPublicUrlException;
use App\Services\PublicHttpClient;
use App\Services\ScreenshotProxy;
use App\Services\ScreenshotService;
use Spatie\Browsershot\Browsershot;

it('sends every browser request through the proxy, loopback included', function () {
    $args = app(ScreenshotService::class)
        ->browsershot('https://example.com/', '127.0.0.1:4321')
        ->createScreenshotCommand()['options']['args'];

    expect($args)->toContain(
        '--proxy-server=127.0.0.1:4321',
        '--proxy-bypass-list=<-loopback>',
        '--force-webrtc-ip-handling-policy=disable_non_proxied_udp',
    );
});

describe('capture', function () {
    beforeEach(function () {
        $this->mock(HostValidator::class)->shouldReceive('resolvePublic')->andReturn(['93.184.215.14']);
        $this->proxy = $this->mock(ScreenshotProxy::class);
        $this->proxy->shouldReceive('start')->andReturn('127.0.0.1:4321');
        $this->proxy->shouldReceive('stop')->once();

        $this->service = Mockery::mock(ScreenshotService::class, [app(PublicHttpClient::class), $this->proxy])->makePartial();
        $this->service->shouldReceive('browsershot')->andReturn(
            Mockery::mock(Browsershot::class)->shouldReceive('save')
                ->andReturnUsing(function (string $path) {
                    $this->savedPath = $path;
                    file_put_contents($path, 'png');
                })->getMock(),
        );
    });

    it('returns the screenshot when the proxy refused nothing', function () {
        $this->proxy->shouldReceive('refusals')->andReturn([]);

        $path = $this->service->capture('https://example.com/');

        expect($path)->toBe($this->savedPath)->toBeFile();
        unlink($path);
    });

    it('discards the screenshot when the page reached a non-public address', function () {
        $this->proxy->shouldReceive('refusals')->andReturn(['169.254.169.254:80']);

        expect(fn () => $this->service->capture('https://example.com/'))
            ->toThrow(NonPublicUrlException::class, '169.254.169.254:80')
            ->and($this->savedPath)->not->toBeFile();
    });
});
