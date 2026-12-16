<?php

namespace App\Providers;

use App\Auth\TimingSafeUserProvider;
use App\Listeners\StampAuthEpoch;
use App\Models\User;
use App\Services\AssetManifest;
use Illuminate\Auth\Events\Login;
use Illuminate\Cache\RateLimiting\Limit;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Gate;
use Illuminate\Support\Facades\RateLimiter;
use Illuminate\Support\ServiceProvider;

class AppServiceProvider extends ServiceProvider
{
    /**
     * Register any application services.
     *
     * Symfony's HTTP method override (`X-HTTP-Method-Override` and `_method`) is
     * turned off entirely; OverrideHttpMethod applies the app's own `_method` rule.
     */
    public function register(): void
    {
        Request::setAllowedHttpMethodOverride([]);

        $this->app->singleton(AssetManifest::class, fn () => new AssetManifest([
            'css' => resource_path('css'),
            'js' => resource_path('js'),
        ]));
    }

    /**
     * Bootstrap any application services.
     */
    public function boot(): void
    {
        Gate::define('manage-app-settings', fn (User $user) => $user->isAdmin());

        Event::listen(Login::class, StampAuthEpoch::class);

        // config/auth.php's users provider. Every failed login, unknown email
        // included, then costs one password hash comparison (register row D31).
        Auth::provider('timing-safe-eloquent', fn ($app, array $config) => new TimingSafeUserProvider($app['hash'], $config['model']));

        $this->configureDemoRateLimiters();
    }

    /**
     * Throttle write-heavy endpoints on the public demo to bound abuse.
     *
     * Both limiters are keyed by IP (not user id) because every demo visitor
     * shares one account — keying by user would lump all visitors into a single
     * bucket. Outside demo mode they resolve to Limit::none(), so production
     * keeps its normal unthrottled single-user behaviour. Chunk uploads get a
     * much higher ceiling: the uploader starts every selected file at once, and
     * the form allows up to 20 files of up to 25 MB (~13 two-MB chunks each), so
     * a single legitimate submission can burst ~260 chunk requests.
     */
    private function configureDemoRateLimiters(): void
    {
        RateLimiter::for('demo-writes', fn (Request $request) => config('klog.is_demo')
            ? Limit::perMinute(30)->by($request->ip())
            : Limit::none());

        RateLimiter::for('demo-chunks', fn (Request $request) => config('klog.is_demo')
            ? Limit::perMinute(300)->by($request->ip())
            : Limit::none());
    }
}
