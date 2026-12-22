<?php

use App\Models\WebClipping;
use App\Services\HostValidator;
use App\Services\PublicHttpClient;
use App\Services\WebClippingContentService;
use Illuminate\Support\Facades\File;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Log;

describe('clippings:fetch-content', function () {
    it('reports when all clippings already have content', function () {
        WebClipping::factory()->withContent()->create();

        $this->artisan('clippings:fetch-content')
            ->expectsOutput('All web clippings already have content.')
            ->assertSuccessful();
    });

    it('fetches nothing for a clipping on a private address, and logs no error', function () {
        Http::fake();
        Log::spy();
        $clipping = WebClipping::factory()->create(['url' => 'http://169.254.169.254/latest/meta-data/']);

        $this->artisan('clippings:fetch-content --limit=0')
            ->expectsOutputToContain('No content: http://169.254.169.254/latest/meta-data/')
            ->assertSuccessful();

        Http::assertNothingSent();
        Log::shouldNotHaveReceived('error');
        expect($clipping->fresh()->content)->toBeNull()
            ->and($clipping->fresh()->fetch_attempts)->toBe(1);
    });

    it('fetches content for clippings without it', function () {
        $mock = Mockery::mock(WebClippingContentService::class);
        $mock->shouldReceive('extractText')->twice()->andReturn([
            'title' => 'Test Page',
            'content' => '<p>Extracted text</p>',
        ]);
        $this->app->instance(WebClippingContentService::class, $mock);

        WebClipping::factory()->count(2)->create();

        $this->artisan('clippings:fetch-content --limit=0')
            ->expectsOutput('Found 2 web clipping(s) to fetch.')
            ->expectsOutputToContain('Fetched 2/2 clippings. 0 failed.')
            ->assertSuccessful();

        expect(WebClipping::whereNotNull('content')->count())->toBe(2);
    });

    it('skips clippings that already have content', function () {
        $mock = Mockery::mock(WebClippingContentService::class);
        $mock->shouldReceive('extractText')->once()->andReturn([
            'title' => 'Test',
            'content' => '<p>Text</p>',
        ]);
        $this->app->instance(WebClippingContentService::class, $mock);

        WebClipping::factory()->withContent()->create();
        WebClipping::factory()->create();

        $this->artisan('clippings:fetch-content --limit=0')
            ->expectsOutput('Found 1 web clipping(s) to fetch.')
            ->assertSuccessful();
    });

    it('handles fetch failures gracefully and continues', function () {
        $callCount = 0;
        $mock = Mockery::mock(WebClippingContentService::class);
        $mock->shouldReceive('extractText')->twice()->andReturnUsing(function () use (&$callCount) {
            $callCount++;
            if ($callCount === 1) {
                throw new RuntimeException('Connection timed out');
            }

            return ['title' => 'Page', 'content' => '<p>Text</p>'];
        });
        $this->app->instance(WebClippingContentService::class, $mock);

        WebClipping::factory()->count(2)->create();

        $this->artisan('clippings:fetch-content --limit=0')
            ->expectsOutput('Found 2 web clipping(s) to fetch.')
            ->expectsOutputToContain('Fetched 1/2 clippings. 1 failed.')
            ->assertSuccessful();
    });

    it('respects the --limit option', function () {
        $mock = Mockery::mock(WebClippingContentService::class);
        $mock->shouldReceive('extractText')->once()->andReturn([
            'title' => 'Page',
            'content' => '<p>Text</p>',
        ]);
        $this->app->instance(WebClippingContentService::class, $mock);

        WebClipping::factory()->count(3)->create();

        $this->artisan('clippings:fetch-content --limit=1')
            ->expectsOutput('Found 1 web clipping(s) to fetch.')
            ->expectsOutputToContain('2 clipping(s) still need content.')
            ->assertSuccessful();
    });

    it('increments fetch_attempts on each try', function () {
        $mock = Mockery::mock(WebClippingContentService::class);
        $mock->shouldReceive('extractText')->once()->andReturn([
            'title' => null,
            'content' => null,
        ]);
        $this->app->instance(WebClippingContentService::class, $mock);

        $clipping = WebClipping::factory()->create();

        $this->artisan('clippings:fetch-content')
            ->assertSuccessful();

        expect($clipping->fresh()->fetch_attempts)->toBe(1);
    });

    it('skips clippings that have reached max attempts', function () {
        WebClipping::factory()->create([
            'content' => null,
            'fetch_attempts' => 14,
        ]);

        $this->artisan('clippings:fetch-content')
            ->expectsOutput('All web clippings already have content.')
            ->assertSuccessful();
    });

    it('warns when content extraction returns empty', function () {
        $mock = Mockery::mock(WebClippingContentService::class);
        $mock->shouldReceive('extractText')->once()->andReturn([
            'title' => null,
            'content' => null,
        ]);
        $this->app->instance(WebClippingContentService::class, $mock);

        WebClipping::factory()->create();

        $this->artisan('clippings:fetch-content')
            ->expectsOutputToContain('No content:')
            ->expectsOutputToContain('Fetched 0/1 clippings. 1 failed.')
            ->assertSuccessful();
    });
});

describe('clippings:fetch-content size limit', function () {
    beforeEach(function () {
        [$this->server, $port, $this->folder] = serveTestScript(<<<'PHP'
            <?php
            $page = '<title>Long</title><body><p>start</p></body><!--';
            echo $page, str_repeat('x', (int) basename($_SERVER['REQUEST_URI']) - strlen($page) - 3), '-->';
            PHP);
        $this->base = "http://public.invalid:{$port}";

        $this->mock(HostValidator::class)->shouldReceive('resolvePublic')->andReturn(['127.0.0.1']);
    });

    afterEach(function () {
        $this->server->stop(1);
        File::deleteDirectory($this->folder);
    });

    it('archives a page of exactly 5 MiB', function () {
        $clipping = WebClipping::factory()->create(['url' => $this->base.'/'.PublicHttpClient::MAX_BODY_BYTES, 'content' => null]);

        $this->artisan('clippings:fetch-content')->assertSuccessful();

        expect($clipping->fresh()->content)->toBe('<p>start</p>')
            ->and($clipping->fresh()->title)->toBe('Long');
    });

    it('refuses a longer page, counting the attempt without logging an error', function () {
        Log::spy();
        $clipping = WebClipping::factory()->create(['url' => $this->base.'/'.(PublicHttpClient::MAX_BODY_BYTES + 1), 'content' => null, 'title' => null]);

        $this->artisan('clippings:fetch-content')
            ->expectsOutputToContain('No content: '.$clipping->url)
            ->assertSuccessful();

        Log::shouldNotHaveReceived('error');
        expect($clipping->fresh()->content)->toBeNull()
            ->and($clipping->fresh()->title)->toBeNull()
            ->and($clipping->fresh()->fetch_attempts)->toBe(1);
    });
});
