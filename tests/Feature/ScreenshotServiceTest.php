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

it('percent-encodes what the browser library would refuse', function () {
    $command = app(ScreenshotService::class)
        ->browsershot('https://example.com/wiki/Zürich?q=ü&a[]=%C3%BC', '127.0.0.1:4321')
        ->createScreenshotCommand();

    expect($command['url'])->toBe('https://example.com/wiki/Z%C3%BCrich?q=%C3%BC&a[]=%C3%BC');
});

describe('capture', function () {
    beforeEach(function () {
        $this->mock(HostValidator::class)->shouldReceive('resolvePublic')->andReturn(['93.184.215.14']);
        $this->proxy = $this->mock(ScreenshotProxy::class);
        $this->proxy->shouldReceive('start')->andReturn('127.0.0.1:4321');
        $this->proxy->shouldReceive('stop')->once();

        $this->browser = Mockery::mock(Browsershot::class);
        $this->service = Mockery::mock(ScreenshotService::class, [app(PublicHttpClient::class), $this->proxy])->makePartial();
        $this->service->shouldReceive('browsershot')->andReturn($this->browser);
    });

    describe('when the browser saves a screenshot', function () {
        beforeEach(function () {
            $this->browser->shouldReceive('save')->andReturnUsing(function (string $path) {
                $this->savedPath = $path;
                file_put_contents($path, 'png');
            });
        });

        it('returns it when the proxy refused no page', function () {
            $this->proxy->shouldReceive('refusedDocuments')->andReturn([]);

            $path = $this->service->capture('https://example.com/');

            expect($path)->toBe($this->savedPath)->toBeFile();
            unlink($path);
        });

        it('discards it when the page navigated to a non-public address', function () {
            $this->proxy->shouldReceive('refusedDocuments')->andReturn(['169.254.169.254:80']);

            expect(fn () => $this->service->capture('https://example.com/'))
                ->toThrow(NonPublicUrlException::class, '169.254.169.254:80')
                ->and($this->savedPath)->not->toBeFile();
        });
    });

    it('refuses an error page when asked to', function () {
        $this->browser->shouldReceive('preventUnsuccessfulResponse')->once()->andReturnSelf();
        $this->browser->shouldReceive('save')->once()->andThrow(new RuntimeException('The given url responds with code 404'));
        $this->proxy->shouldReceive('refusals')->andReturn([]);

        expect(fn () => $this->service->capture('https://example.com/', refuseErrorPage: true))
            ->toThrow(RuntimeException::class, 'code 404');
    });

    describe('the size limit', function () {
        beforeEach(function () {
            $this->proxy->shouldReceive('refusedDocuments')->andReturn([]);
            $this->saveBytes = fn (int $bytes) => $this->browser->shouldReceive('save')->andReturnUsing(function (string $path) use ($bytes) {
                $this->savedPath = $path;
                $file = fopen($path, 'w');
                ftruncate($file, $bytes);
                fclose($file);
            });
        });

        it('keeps a screenshot of exactly 50 MiB', function () {
            ($this->saveBytes)(ScreenshotService::MAX_BYTES);

            $path = $this->service->capture('https://example.com/');

            expect($path)->toBeFile();
            unlink($path);
        });

        it('deletes a longer one and fails', function () {
            ($this->saveBytes)(ScreenshotService::MAX_BYTES + 1);

            expect(fn () => $this->service->capture('https://example.com/'))
                ->toThrow(RuntimeException::class, 'byte limit')
                ->and($this->savedPath)->not->toBeFile();
        });
    });

    it('deletes what a failed capture left behind', function () {
        $this->browser->shouldReceive('save')->andReturnUsing(function (string $path) {
            $this->savedPath = $path;
            file_put_contents($path, 'half');
            throw new RuntimeException('timed out');
        });
        $this->proxy->shouldReceive('refusals')->andReturn([]);

        expect(fn () => $this->service->capture('https://example.com/'))
            ->toThrow(RuntimeException::class, 'timed out')
            ->and($this->savedPath)->not->toBeFile();
    });

    it('counts a capture that failed after a refusal as non-public, not as an error', function () {
        $this->browser->shouldReceive('save')->andThrow(new RuntimeException('net::ERR_TUNNEL_CONNECTION_FAILED'));
        $this->proxy->shouldReceive('refusals')->andReturn(['localtest.me:443']);

        expect(fn () => $this->service->capture('https://example.com/'))
            ->toThrow(NonPublicUrlException::class, 'localtest.me:443');
    });

    it('passes on a failure the proxy had no part in', function () {
        $this->browser->shouldReceive('save')->andThrow(new RuntimeException('Chrome crashed'));
        $this->proxy->shouldReceive('refusals')->andReturn([]);

        expect(fn () => $this->service->capture('https://example.com/'))
            ->toThrow(RuntimeException::class, 'Chrome crashed');
    });
});
