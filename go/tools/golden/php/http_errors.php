<?php

// http_errors.json: the error responses of architecture 2.8, as Laravel sends
// them with debug off, for go/internal/web (fail and the error templates) and
// the error templates' own test (go/internal/web/templates).
//
// Every case runs in process through the HTTP kernel, once as a browser asks
// (Accept: text/html) and once as a script asks (Accept: application/json).
// "headers" keeps Content-Type, Allow, Retry-After, Cache-Control, Location
// and the X-RateLimit counters when the response has them; "security_headers"
// is whether SecurityHeaders ran (2.2 step 6). Statuses without a route in
// the app (401, 402, 403, 429, 500 and the model 404) come from routes this
// script registers under /__golden/, in the web group, and nowhere else. The
// clock is frozen, so Retry-After is stable. One case runs only as a script
// asks: the memory store's 404 for an unknown upload (the form posts it as
// JSON from the chunked-upload path).

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\Memory;
use App\Models\User;
use Illuminate\Auth\Access\AuthorizationException;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Http\Request;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Route;

return golden_script(function (): array {
    if ((int) ini_get('post_max_size') <= 0) {
        throw new RuntimeException('post_max_size must be set for the 413 case');
    }
    $code = Artisan::call('migrate', ['--force' => true]);
    if ($code !== 0) {
        throw new RuntimeException("migrate exited {$code}:\n".Artisan::output());
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));

    $kernel = app(Kernel::class);

    Route::middleware('web')->prefix('__golden')->group(function (): void {
        Route::get('abort/{status}', fn (string $status) => abort((int) $status));
        Route::get('unauthorized', function (): never {
            throw new AuthorizationException;
        });
        Route::get('memories/{memory}', fn (Memory $memory) => 'found');
        Route::get('throttled', fn () => 'ok')->middleware('throttle:1,1');
        Route::get('server-error', function (): never {
            throw new RuntimeException('golden: a server error');
        });
    });
    app('router')->getRoutes()->refreshNameLookups();
    app('router')->getRoutes()->refreshActionLookups();

    $send = function (string $method, string $path, array $headersIn, array $form = [], array $server = []) use ($kernel): array {
        foreach ($headersIn as $name => $value) {
            $server['HTTP_'.strtoupper(str_replace('-', '_', $name))] = $value;
        }
        $request = Request::create('http://localhost'.$path, $method, $form, [], [], $server);
        $response = $kernel->handle($request);
        ob_start();
        $response->sendContent();
        $body = (string) ob_get_clean();
        $kernel->terminate($request, $response);

        $headers = [];
        foreach (['Content-Type', 'Allow', 'Retry-After', 'Cache-Control', 'Location', 'X-RateLimit-Limit', 'X-RateLimit-Remaining'] as $name) {
            if ($response->headers->has($name)) {
                $headers[$name] = $response->headers->get($name);
            }
        }

        return [
            'status' => $response->getStatusCode(),
            'headers' => (object) $headers,
            'security_headers' => $response->headers->has('X-Frame-Options'),
            'body' => $body,
        ];
    };

    $html = ['Accept' => 'text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8'];
    $json = ['Accept' => 'application/json'];
    $form = ['CONTENT_TYPE' => 'application/x-www-form-urlencoded'];

    // [name, method, path, form fields, extra server variables]
    $requests = [
        ['400 malformed url', 'GET', '/%FF', [], []],
        ['400 malformed url under a route', 'GET', '/media/%FF', [], []],
        ['401 unauthenticated', 'GET', '/', [], []],
        ['401 abort', 'GET', '/__golden/abort/401', [], []],
        ['402 abort', 'GET', '/__golden/abort/402', [], []],
        ['403 abort', 'GET', '/__golden/abort/403', [], []],
        ['403 authorization', 'GET', '/__golden/unauthorized', [], []],
        ['404 route', 'GET', '/no-such-page', [], []],
        ['404 route nested with trailing slash', 'GET', '/no/such/page/', [], []],
        ['404 options on an unknown path', 'OPTIONS', '/api/x', [], ['HTTP_ACCESS_CONTROL_REQUEST_METHOD' => 'POST', 'HTTP_ORIGIN' => 'http://elsewhere.test']],
        ['404 model', 'GET', '/__golden/memories/999', [], []],
        ['404 abort', 'GET', '/__golden/abort/404', [], []],
        ['405 post on a get route', 'POST', '/offline', [], $form],
        ['405 put on a get and post route', 'PUT', '/login', [], $form],
        ['405 overridden method', 'POST', '/memories', ['_method' => 'DELETE'], $form],
        ['405 delete on the root', 'DELETE', '/', [], []],
        ['options on a get and post route', 'OPTIONS', '/login', [], []],
        ['options on the root', 'OPTIONS', '/', [], []],
        ['options on a delete route', 'OPTIONS', '/memories/1', [], []],
        ['413 content length over post_max_size', 'POST', '/login', [], $form + ['CONTENT_LENGTH' => '999999999999']],
        ['419 missing token', 'POST', '/login', ['email' => 'a@example.test'], $form],
        ['429 throttled', 'GET', '/__golden/throttled', [], []],
        ['500 server error', 'GET', '/__golden/server-error', [], []],
    ];

    $cases = [];
    foreach ($requests as [$name, $method, $path, $fields, $server]) {
        foreach (['html' => $html, 'json' => $json] as $variant => $headersIn) {
            if ($name === '429 throttled') {
                $send($method, $path, $headersIn, $fields, $server);
            }
            $cases[] = ['name' => "{$name} ({$variant})", 'method' => $method, 'path' => $path,
                'headers_in' => (object) $headersIn] + $send($method, $path, $headersIn, $fields, $server);
        }
    }

    // A memory store naming an upload that does not exist, as a script
    // asks: attachUploadSessions' firstOrFail() is a 404 whose message names
    // the model and no ids. It needs a signed-in user and a session whose
    // CSRF token the form carries: a first request starts the session (the
    // array driver keeps it in this process), then the post sends its cookie.
    $member = User::factory()->create(['name' => 'Golden', 'email' => 'golden@example.test']);
    $start = Request::create('http://localhost/login', 'GET', [], [], [], $html);
    $started = $kernel->handle($start);
    $kernel->terminate($start, $started);
    $cookies = [];
    foreach ($started->headers->getCookies() as $cookie) {
        $cookies[$cookie->getName()] = $cookie->getValue();
    }
    if (! isset($cookies[config('session.cookie')])) {
        throw new RuntimeException('GET /login set no session cookie');
    }
    $token = app('session')->driver()->token();
    $upload = '9b2f0c3e-5d1a-4c7b-8e6f-0a1b2c3d4e5f';
    Auth::guard('web')->setUser($member);
    $store = Request::create('http://localhost/memories', 'POST',
        ['_token' => $token, 'memory_date' => '2026-01-15', 'uploads' => [$upload]], $cookies, [],
        ['CONTENT_TYPE' => 'application/x-www-form-urlencoded', 'HTTP_ACCEPT' => $json['Accept']]);
    $stored = $kernel->handle($store);
    ob_start();
    $stored->sendContent();
    $storedBody = (string) ob_get_clean();
    $kernel->terminate($store, $stored);
    Auth::guard('web')->forgetUser();
    $storedHeaders = [];
    foreach (['Content-Type', 'Allow', 'Retry-After', 'Cache-Control', 'Location', 'X-RateLimit-Limit', 'X-RateLimit-Remaining'] as $name) {
        if ($stored->headers->has($name)) {
            $storedHeaders[$name] = $stored->headers->get($name);
        }
    }
    if (Memory::query()->withTrashed()->exists()) {
        throw new RuntimeException('the failed memory store left a memory behind');
    }
    $cases[] = ['name' => '404 unknown upload on the memory store (json)', 'method' => 'POST', 'path' => '/memories',
        'headers_in' => (object) $json, 'status' => $stored->getStatusCode(), 'headers' => (object) $storedHeaders,
        'security_headers' => $stored->headers->has('X-Frame-Options'), 'body' => $storedBody];

    // `artisan down --retry=5` writes storage/framework/down, inside the
    // scratch folder (boot.php checked storage_path()), with the file driver.
    if (config('app.maintenance.driver') !== 'file') {
        throw new RuntimeException('the maintenance driver must be "file"');
    }
    if (Artisan::call('down', ['--retry' => 5]) !== 0) {
        throw new RuntimeException('down failed: '.Artisan::output());
    }
    try {
        foreach ([['503 maintenance', 'GET', '/login'], ['503 maintenance on an unknown path', 'GET', '/no-such-page'],
            ['503 maintenance on options', 'OPTIONS', '/login']] as [$name, $method, $path]) {
            foreach (['html' => $html, 'json' => $json] as $variant => $headersIn) {
                $cases[] = ['name' => "{$name} ({$variant})", 'method' => $method, 'path' => $path,
                    'headers_in' => (object) $headersIn] + $send($method, $path, $headersIn);
            }
        }
    } finally {
        Artisan::call('up');
    }

    return ['cases' => $cases];
});
