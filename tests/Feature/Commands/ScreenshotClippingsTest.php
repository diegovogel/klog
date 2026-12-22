<?php

use App\Models\Media;
use App\Models\WebClipping;
use App\Services\HostValidator;
use App\Services\MediaStorageService;
use App\Services\PublicHttpClient;
use App\Services\ScreenshotProxy;
use App\Services\ScreenshotService;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Storage;
use Spatie\Browsershot\Browsershot;

describe('clippings:screenshot', function () {
    it('counts an oversized screenshot as a failed attempt and stores nothing', function () {
        Storage::fake('local');
        Log::spy();
        $this->mock(HostValidator::class)->shouldReceive('resolvePublic')->andReturn(['93.184.215.14']);
        $proxy = $this->mock(ScreenshotProxy::class);
        $proxy->shouldReceive('start')->andReturn('127.0.0.1:4321');
        $proxy->shouldReceive('refusedDocuments')->andReturn([]);
        $proxy->shouldReceive('stop');
        $saved = null;
        $browser = Mockery::mock(Browsershot::class);
        $browser->shouldReceive('save')->andReturnUsing(function (string $path) use (&$saved) {
            $saved = $path;
            $file = fopen($path, 'w');
            ftruncate($file, ScreenshotService::MAX_BYTES + 1);
            fclose($file);
        });
        $service = Mockery::mock(ScreenshotService::class, [app(PublicHttpClient::class), $proxy])->makePartial();
        $service->shouldReceive('browsershot')->andReturn($browser);
        $this->app->instance(ScreenshotService::class, $service);
        $clipping = WebClipping::factory()->create();

        $this->artisan('clippings:screenshot')
            ->expectsOutputToContain('Captured 0/1 screenshots. 1 failed.')
            ->assertSuccessful();

        Log::shouldHaveReceived('error')->once();
        expect($saved)->not->toBeFile()
            ->and(Media::count())->toBe(0)
            ->and(Storage::disk('local')->allFiles())->toBe([])
            ->and($clipping->fresh()->screenshot_attempts)->toBe(1);
    });

    it('fails when Browsershot is not installed', function () {
        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(false);
        $this->app->instance(ScreenshotService::class, $mock);

        $this->artisan('clippings:screenshot')
            ->expectsOutput('Browsershot is not installed. Run: php artisan clippings:install-screenshots')
            ->assertFailed();
    });

    it('reports when all clippings already have screenshots', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $this->app->instance(ScreenshotService::class, $mock);

        $clipping = WebClipping::factory()->create();
        Media::factory()->image()->create([
            'mediable_type' => WebClipping::class,
            'mediable_id' => $clipping->id,
        ]);

        $this->artisan('clippings:screenshot')
            ->expectsOutput('All web clippings already have screenshots.')
            ->assertSuccessful();
    });

    it('skips a clipping on a private address without starting a browser or logging an error', function (string $url) {
        Storage::fake('local');
        Log::spy();
        $this->mock(ScreenshotProxy::class)->shouldNotReceive('start');
        $clipping = WebClipping::factory()->create(['url' => $url]);

        $this->artisan('clippings:screenshot')
            ->expectsOutputToContain("Skipped, not a public address: {$url}")
            ->assertSuccessful();

        Log::shouldNotHaveReceived('error');
        expect($clipping->fresh()->screenshot)->toBeNull();
    })->with([
        'cloud metadata' => 'http://169.254.169.254/latest/meta-data/',
        'loopback' => 'http://127.0.0.1:8080/',
        'not http' => 'file:///etc/passwd',
    ]);

    it('captures screenshots for clippings without one', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->twice()->andReturnUsing(function () {
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        WebClipping::factory()->count(2)->create();

        $this->artisan('clippings:screenshot --limit=0')
            ->expectsOutput('Found 2 web clipping(s) to screenshot.')
            ->expectsOutputToContain('Captured 2/2 screenshots. 0 failed.')
            ->assertSuccessful();

        expect(Media::where('mediable_type', WebClipping::class)->count())->toBe(2);
    });

    it('skips clippings that already have a screenshot', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andReturnUsing(function () {
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        // One with screenshot, one without
        $withScreenshot = WebClipping::factory()->create();
        Media::factory()->image()->create([
            'mediable_type' => WebClipping::class,
            'mediable_id' => $withScreenshot->id,
        ]);
        WebClipping::factory()->create();

        $this->artisan('clippings:screenshot --limit=0')
            ->expectsOutput('Found 1 web clipping(s) to screenshot.')
            ->assertSuccessful();

        expect(Media::where('mediable_type', WebClipping::class)->count())->toBe(2);
    });

    it('handles capture failures gracefully and continues', function () {
        Storage::fake('local');

        $callCount = 0;
        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->twice()->andReturnUsing(function () use (&$callCount) {
            $callCount++;
            if ($callCount === 1) {
                throw new RuntimeException('Connection timed out');
            }

            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        WebClipping::factory()->count(2)->create();

        $this->artisan('clippings:screenshot --limit=0')
            ->expectsOutput('Found 2 web clipping(s) to screenshot.')
            ->expectsOutputToContain('Captured 1/2 screenshots. 1 failed.')
            ->assertSuccessful();

        expect(Media::where('mediable_type', WebClipping::class)->count())->toBe(1);
    });

    it('respects the --limit option', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andReturnUsing(function () {
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        WebClipping::factory()->count(3)->create();

        $this->artisan('clippings:screenshot --limit=1')
            ->expectsOutput('Found 1 web clipping(s) to screenshot.')
            ->expectsOutputToContain('2 clipping(s) still need screenshots.')
            ->assertSuccessful();

        expect(Media::where('mediable_type', WebClipping::class)->count())->toBe(1);
    });

    it('increments screenshot_attempts on each try', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andThrow(new RuntimeException('Failed'));
        $this->app->instance(ScreenshotService::class, $mock);

        $clipping = WebClipping::factory()->create();

        $this->artisan('clippings:screenshot')
            ->assertSuccessful();

        expect($clipping->fresh()->screenshot_attempts)->toBe(1);
    });

    it('skips clippings that have reached max screenshot attempts', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $this->app->instance(ScreenshotService::class, $mock);

        WebClipping::factory()->create([
            'screenshot_attempts' => 14,
        ]);

        $this->artisan('clippings:screenshot')
            ->expectsOutput('All web clippings already have screenshots.')
            ->assertSuccessful();
    });

    it('recaptures all clippings when --force is used', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $refusesErrorPage = [];
        $mock->shouldReceive('capture')->twice()->andReturnUsing(function (string $url, bool $refuseErrorPage) use (&$refusesErrorPage) {
            $refusesErrorPage[$url] = $refuseErrorPage;
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        // One with screenshot, one without
        $withScreenshot = WebClipping::factory()->create();
        $oldMedia = Media::factory()->image()->create([
            'mediable_type' => WebClipping::class,
            'mediable_id' => $withScreenshot->id,
        ]);
        Storage::disk('local')->put($oldMedia->path, 'old-screenshot');
        $without = WebClipping::factory()->create();

        $this->artisan('clippings:screenshot --force --limit=0')
            ->expectsOutput('Found 2 web clipping(s) to screenshot.')
            ->expectsOutputToContain('Captured 2/2 screenshots. 0 failed.')
            ->assertSuccessful();

        // Old media should be deleted, new ones created
        expect(Media::find($oldMedia->id))->toBeNull();
        expect(Media::where('mediable_type', WebClipping::class)->count())->toBe(2);
        expect(Storage::disk('local')->exists($oldMedia->path))->toBeFalse();

        // An error page may be a first screenshot, but never replaces one
        expect($refusesErrorPage)->toEqual([$withScreenshot->url => true, $without->url => false]);
    });

    it('keeps the old screenshot when a forced capture fails', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andThrow(new RuntimeException('Chrome crashed'));
        $this->app->instance(ScreenshotService::class, $mock);

        $clipping = WebClipping::factory()->create();
        $old = Media::factory()->image()->create([
            'mediable_type' => WebClipping::class,
            'mediable_id' => $clipping->id,
        ]);
        Storage::disk('local')->put($old->path, 'old-screenshot');

        $this->artisan('clippings:screenshot --force')->assertSuccessful();

        expect(Media::find($old->id))->not->toBeNull()
            ->and(Storage::disk('local')->exists($old->path))->toBeTrue();
    });

    it('keeps the old screenshot when storing a forced capture fails', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andReturnUsing(fn () => tempnam(sys_get_temp_dir(), 'klog_test_'));
        $this->app->instance(ScreenshotService::class, $mock);
        $this->mock(MediaStorageService::class)->shouldReceive('storeScreenshotForClipping')
            ->once()
            ->andThrow(new RuntimeException('disk full'));

        $clipping = WebClipping::factory()->create();
        $old = Media::factory()->image()->create([
            'mediable_type' => WebClipping::class,
            'mediable_id' => $clipping->id,
        ]);
        Storage::disk('local')->put($old->path, 'old-screenshot');

        $this->artisan('clippings:screenshot --force')->assertSuccessful();

        expect(Media::find($old->id))->not->toBeNull()
            ->and(Storage::disk('local')->exists($old->path))->toBeTrue();
    });

    it('keeps only the old screenshot when its row cannot be deleted', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andReturnUsing(function () {
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        $clipping = WebClipping::factory()->create();
        $old = Media::factory()->image()->create([
            'mediable_type' => WebClipping::class,
            'mediable_id' => $clipping->id,
        ]);
        Storage::disk('local')->put($old->path, 'old-screenshot');
        Media::deleting(fn () => throw new RuntimeException('disk I/O error'));

        $this->artisan('clippings:screenshot --force')->assertSuccessful();

        expect(Media::pluck('id')->all())->toBe([$old->id])
            ->and(Storage::disk('local')->allFiles())->toBe([$old->path]);
    });

    it('includes clippings at max attempts when --force is used', function () {
        Storage::fake('local');

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->once()->andReturn(true);
        $mock->shouldReceive('capture')->once()->andReturnUsing(function () {
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        WebClipping::factory()->create([
            'screenshot_attempts' => 14,
        ]);

        $this->artisan('clippings:screenshot --force')
            ->expectsOutput('Found 1 web clipping(s) to screenshot.')
            ->expectsOutputToContain('Captured 1/1 screenshots. 0 failed.')
            ->assertSuccessful();
    });

    it('keeps no screenshot of a clipping deleted for good during the capture', function (bool $force) {
        Storage::fake('local');
        Log::spy();
        $clipping = WebClipping::factory()->create();
        if ($force) {
            Storage::disk('local')->put('uploads/old.png', 'old');
            $clipping->screenshot()->create(Media::factory()->image()->raw(['path' => 'uploads/old.png', 'mediable_id' => $clipping->id]));
        }

        $mock = Mockery::mock(ScreenshotService::class);
        $mock->shouldReceive('isAvailable')->andReturn(true);
        $mock->shouldReceive('capture')->once()->andReturnUsing(function () use ($clipping) {
            $clipping->memory->forceDeleteWithRelations();
            $path = tempnam(sys_get_temp_dir(), 'klog_test_');
            file_put_contents($path, str_repeat('x', 512));

            return $path;
        });
        $this->app->instance(ScreenshotService::class, $mock);

        $this->artisan($force ? 'clippings:screenshot --force' : 'clippings:screenshot')
            ->expectsOutputToContain('Skipped, deleted during the capture:')
            ->assertSuccessful();

        Log::shouldNotHaveReceived('error');
        expect(Media::withTrashed()->count())->toBe(0)
            ->and(Storage::disk('local')->allFiles())->toBe([]);
    })->with(['first capture' => false, 'recapture' => true]);
});
