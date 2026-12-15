<?php

use App\Models\User;
use App\Services\AssetManifest;
use Illuminate\Testing\TestResponse;

/**
 * The directives of a Cache-Control header, sorted, so the assertion does not
 * depend on the order Symfony writes them in.
 *
 * @return array<int, string>
 */
function cacheControlDirectives(?string $header): array
{
    $directives = array_map('trim', explode(',', (string) $header));
    sort($directives);

    return $directives;
}

/**
 * A cached error under an asset address would outlive the mistake by a year,
 * so an error must never carry the long-lived header of a served file.
 */
function expectNotCacheable(TestResponse $response): void
{
    expect((string) $response->headers->get('Cache-Control'))
        ->not->toContain('immutable')
        ->not->toContain('max-age')
        ->not->toContain('public');
}

describe('asset route', function () {
    it('serves a stylesheet from its versioned address', function () {
        $response = $this->get(app(AssetManifest::class)->url('css/app.css'));

        $response->assertSuccessful()
            ->assertHeader('Content-Type', 'text/css; charset=utf-8')
            ->assertHeader('X-Content-Type-Options', 'nosniff');

        expect(cacheControlDirectives($response->headers->get('Cache-Control')))
            ->toBe(['immutable', 'max-age=31536000', 'public'])
            ->and($response->streamedContent())->toBe(file_get_contents(resource_path('css/app.css')));
    });

    it('serves a script from its versioned address', function () {
        $response = $this->get(app(AssetManifest::class)->url('js/app.js'));

        $response->assertSuccessful()
            ->assertHeader('Content-Type', 'text/javascript; charset=utf-8')
            ->assertHeader('X-Content-Type-Options', 'nosniff');

        expect(cacheControlDirectives($response->headers->get('Cache-Control')))
            ->toBe(['immutable', 'max-age=31536000', 'public'])
            ->and($response->streamedContent())->toBe(file_get_contents(resource_path('js/app.js')));
    });

    it('serves nested files under the same version', function (string $path, string $contentType) {
        $this->get(app(AssetManifest::class)->url($path))
            ->assertSuccessful()
            ->assertHeader('Content-Type', $contentType);
    })->with([
        'nested stylesheet' => ['css/components/memory-card.css', 'text/css; charset=utf-8'],
        'nested script' => ['js/lib/http.js', 'text/javascript; charset=utf-8'],
    ]);

    it('uses a root-relative address with the version in the path', function () {
        $assets = app(AssetManifest::class);

        expect($assets->url('css/app.css'))->toBe('/assets/'.$assets->version().'/css/app.css');
    });

    it('starts no session and sets no cookie', function () {
        $response = $this->get(app(AssetManifest::class)->url('css/app.css'));

        expect($response->headers->has('Set-Cookie'))->toBeFalse()
            ->and($response->headers->getCookies())->toBeEmpty()
            ->and($this->get('/login')->headers->getCookies())->not->toBeEmpty();
    });

    it('is registered outside the web middleware group', function () {
        expect(app('router')->getRoutes()->getByName('assets.show')->gatherMiddleware())->toBe([]);
    });

    it('keeps serving assets while the app is in maintenance mode', function () {
        config(['app.maintenance.driver' => 'cache', 'app.maintenance.store' => 'array']);

        $this->app->maintenanceMode()->activate(['status' => 503, 'retry' => 60]);

        $this->get('/login')->assertServiceUnavailable();

        $response = $this->get(app(AssetManifest::class)->url('css/app.css'));

        $response->assertSuccessful();

        expect(cacheControlDirectives($response->headers->get('Cache-Control')))
            ->toBe(['immutable', 'max-age=31536000', 'public']);

        $this->get('/assets/0000000000000000/css/app.css')->assertNotFound();
    });

    it('does not let an error be cached', function (string $method, int $status) {
        $response = $this->call($method, app(AssetManifest::class)->url('css/app.css'));

        expect($response->getStatusCode())->toBe($status);

        expectNotCacheable($response);
    })->with([
        'POST' => ['POST', 405],
        'DELETE' => ['DELETE', 405],
    ]);

    it('returns 404 for a version that is not the current one', function (string $version) {
        expectNotCacheable($this->get("/assets/{$version}/css/app.css")->assertNotFound());
    })->with([
        'another hash' => '0000000000000000',
        'a word' => 'latest',
        'the current version in upper case' => fn () => strtoupper(app(AssetManifest::class)->version()),
        'the current version with a suffix' => fn () => app(AssetManifest::class)->version().'0',
    ]);

    it('returns 404 for a path that is not an asset file', function (string $path) {
        $version = app(AssetManifest::class)->version();

        expectNotCacheable($this->get("/assets/{$version}/{$path}")->assertNotFound());
    })->with([
        'unknown stylesheet' => 'css/missing.css',
        'unknown script' => 'js/missing.js',
        'folder' => 'css',
        'folder with a slash' => 'css/',
        'asset in upper case' => 'CSS/APP.CSS',
        'php file' => 'js/app.php',
        'php file outside the folders' => '../app/Models/User.php',
        'blade view' => 'views/memory-feed.blade.php',
        'blade view through a parent folder' => 'css/../views/memory-feed.blade.php',
        'blade view, encoded parent folder' => 'css/%2e%2e/views/memory-feed.blade.php',
        'asset through a parent folder' => 'css/../css/app.css',
        'asset through a current folder' => 'css/./app.css',
        'asset with a doubled slash' => 'css//app.css',
        'parent folders' => '../../.env',
        'parent folders from an asset folder' => 'css/../../.env',
        'encoded slashes' => '..%2F..%2F.env',
        'encoded dots' => '%2e%2e/%2e%2e/.env',
        'encoded dots and slashes' => '%2e%2e%2f%2e%2e%2f.env',
        'double-encoded slashes' => '..%252F..%252F.env',
        'double-encoded dots' => '%252e%252e/%252e%252e/.env',
        'encoded backslashes' => 'css%5C..%5C..%5C.env',
        'overlong dots' => '....//....//.env',
        'absolute path' => '/etc/passwd',
        'encoded absolute path' => '%2Fetc%2Fpasswd',
        'null byte' => 'css/app.css%00.php',
        'env file' => '.env',
    ]);
});

describe('layout asset tags', function () {
    it('links the versioned stylesheet and module script on the login page', function () {
        $assets = app(AssetManifest::class);

        $this->get('/login')
            ->assertSuccessful()
            ->assertSee('<link rel="stylesheet" href="'.$assets->url('css/app.css').'">', false)
            ->assertSee('<script type="module" src="'.$assets->url('js/app.js').'"></script>', false)
            ->assertDontSee('/build/', false);
    });

    it('links the versioned stylesheet and module script on the feed', function () {
        $assets = app(AssetManifest::class);

        $this->actingAs(User::factory()->create())
            ->get('/')
            ->assertSuccessful()
            ->assertSee('<link rel="stylesheet" href="'.$assets->url('css/app.css').'">', false)
            ->assertSee('<script type="module" src="'.$assets->url('js/app.js').'"></script>', false)
            ->assertDontSee('/build/', false);
    });
});
