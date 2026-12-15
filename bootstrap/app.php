<?php

use App\Http\Controllers\AssetController;
use App\Http\Middleware\BlockInDemo;
use App\Http\Middleware\DropForeignReferer;
use App\Http\Middleware\EnsureTwoFactorChallenge;
use App\Http\Middleware\EnsureUserActive;
use App\Http\Middleware\OverrideHttpMethod;
use App\Http\Middleware\RequireAdmin;
use App\Http\Middleware\SecurityHeaders;
use App\Http\Middleware\ValidateCsrfToken;
use Illuminate\Foundation\Application;
use Illuminate\Foundation\Configuration\Exceptions;
use Illuminate\Foundation\Configuration\Middleware;
use Illuminate\Foundation\Http\Middleware\ValidateCsrfToken as BaseValidateCsrfToken;
use Illuminate\Http\Middleware\HandleCors;
use Illuminate\Support\Facades\Route;

return Application::configure(basePath: dirname(__DIR__))
    ->withRouting(
        web: __DIR__.'/../routes/web.php',
        commands: __DIR__.'/../routes/console.php',
        health: env('HEALTH_CHECK_ENABLED', false) ? '/up' : null,
        then: function (): void {
            // Registered outside the "web" middleware group on purpose: asset
            // requests start no session, set no cookie and need no CSRF token.
            // Global middleware (SecurityHeaders) still applies.
            Route::get('assets/{version}/{path}', [AssetController::class, 'show'])
                ->where('path', '.*')
                ->name('assets.show');
        },
    )
    ->withMiddleware(function (Middleware $middleware): void {
        $middleware->redirectGuestsTo('/login');
        $middleware->append(SecurityHeaders::class);

        // The app has no API and no CORS routes; HandleCors answered preflights
        // on the framework's default paths (api/*), even during maintenance.
        $middleware->remove(HandleCors::class);

        // Symfony's own override is off (AppServiceProvider). This applies the
        // app's `_method` rule, after maintenance and the size check, before routing.
        $middleware->append(OverrideHttpMethod::class);

        // back() and the failed-validation redirect trust only a same-origin Referer.
        $middleware->append(DropForeignReferer::class);

        // Laravel's token check plus Go's cross-origin header check, no XSRF-TOKEN.
        $middleware->web(replace: [BaseValidateCsrfToken::class => ValidateCsrfToken::class]);

        // CSS and JS were static files before and stayed reachable in maintenance
        // mode. Keep that, so a page rendered just before "down" (every demo
        // reset, every deploy) still gets its styles and scripts.
        $middleware->preventRequestsDuringMaintenance(except: ['assets/*']);

        // In demo mode the per-IP write throttles must see the real client IP.
        // Trust ONLY the specific fronting proxy CIDRs given in DEMO_TRUSTED_PROXIES
        // (comma-separated). Left unset, no forwarded headers are trusted, so
        // request()->ip() is the direct REMOTE_ADDR — correct when the demo points
        // straight at the origin (how it's deployed). Never trust '*': that lets a
        // direct client spoof X-Forwarded-For and evade the throttles. Scoped to
        // demo so production proxy handling is untouched (env() matches the
        // HEALTH_CHECK_ENABLED pattern below).
        if (env('IS_DEMO', false)) {
            $demoProxies = (string) env('DEMO_TRUSTED_PROXIES', '');

            if ($demoProxies !== '' && $demoProxies !== '*') {
                $middleware->trustProxies(at: explode(',', $demoProxies));
            }
        }
        $middleware->alias([
            'two-factor' => EnsureTwoFactorChallenge::class,
            'admin' => RequireAdmin::class,
            'user-active' => EnsureUserActive::class,
            'block-in-demo' => BlockInDemo::class,
        ]);
    })
    ->withExceptions(function (Exceptions $exceptions): void {
        //
    })->create();
