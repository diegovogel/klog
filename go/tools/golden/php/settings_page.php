<?php

// settings_page.json: GET /settings and the authenticator setup page, for
// go/internal/web's templates and view models.
//
// Each case is one signed-in user and what its session holds, sent through the
// HTTP kernel. It records the HTML inside <main>. The Go test puts the same
// state in a session of its own, so a case names it in data: the user's
// two-factor state, the flashed messages, the error bags and the old input.
// The authenticator add-on is not installed here, so a stand-in answers for
// it: the Go app has it built in (planned difference 1), and the setup page's
// QR code is drawn by each app its own way and cut from the comparison.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\User;
use App\Services\AuthenticatorService;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Cookie\Middleware\EncryptCookies;
use Illuminate\Http\Request;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\MessageBag;
use Illuminate\Support\Str;
use Illuminate\Support\ViewErrorBag;

const GOLDEN_TOTP_SECRET = 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP';

return golden_script(function (): array {
    if (Artisan::call('migrate', ['--force' => true]) !== 0) {
        throw new RuntimeException('migrate failed: '.Artisan::output());
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));
    app()->instance(AuthenticatorService::class, new class extends AuthenticatorService
    {
        public function isAvailable(): bool
        {
            return true;
        }

        public function generateSecret(): string
        {
            return GOLDEN_TOTP_SECRET;
        }

        public function qrCodeUri(User $user, string $secret): string
        {
            return 'otpauth://totp/golden';
        }

        public function generateQrCodeSvg(string $uri): string
        {
            return '<svg></svg>';
        }
    });
    EncryptCookies::except((string) config('session.cookie'));
    $kernel = app(Kernel::class);

    $codes = fn (int $n): array => array_map(fn (int $i) => "golden-hash-{$i}", range(1, $n));
    $users = [];
    foreach (['off' => [null, 0], 'email' => ['email', 8], 'one-code' => ['email', 1], 'authenticator' => ['authenticator', 2]] as $kind => [$method, $left]) {
        $user = User::factory()->create(['name' => "Golden {$kind}", 'email' => "{$kind}@example.test"]);
        if ($method !== null) {
            $user->forceFill([
                'two_factor_method' => $method,
                'two_factor_confirmed_at' => Carbon::now(),
                'two_factor_recovery_codes' => $codes($left),
            ])->save();
        }
        $users[$kind] = $user->fresh();
    }

    $send = function (string $name, string $kind, array $state, string $path = '/settings') use ($kernel, $users): array {
        $session = ['_token' => 'golden-csrf', 'two_factor_confirmed' => true];
        foreach (['success', 'error', 'recovery_codes'] as $key) {
            if (isset($state[$key])) {
                $session[$key] = $state[$key];
            }
        }
        if (isset($state['old'])) {
            $session['_old_input'] = $state['old'];
        }
        if (isset($state['errors'])) {
            $bags = new ViewErrorBag;
            foreach ($state['errors'] as $bag => $messages) {
                $bags->put($bag, new MessageBag($messages));
            }
            $session['errors'] = $bags;
        }
        if (! empty($state['setup'])) {
            $session['two_factor_setup_authorized_at'] = Carbon::now()->getTimestamp();
        }

        $store = app('session')->driver();
        $store->flush();
        $id = Str::random(40);
        $store->setId($id);
        $store->put($session);
        $store->save();
        $store->flush();

        Auth::guard('web')->setUser($users[$kind]);
        $request = Request::create('http://localhost'.$path, 'GET', [], [(string) config('session.cookie') => $id]);
        $response = $kernel->handle($request);
        $kernel->terminate($request, $response);
        Auth::guard('web')->forgetUser();

        $body = (string) $response->getContent();
        $from = strpos($body, '<main class="layout__main">');
        $to = strrpos($body, '</main>');
        if ($response->getStatusCode() !== 200 || $from === false || $to === false) {
            throw new RuntimeException("case {$name}: status ".$response->getStatusCode().' without a main element');
        }
        if (! str_contains($body, 'value="golden-csrf"')) {
            throw new RuntimeException("case {$name}: the prepared session was not used");
        }

        return [
            'name' => $name,
            'user' => $kind,
            'path' => $path,
            'state' => (object) $state,
            'main' => golden_str(substr($body, $from, $to - $from)),
        ];
    };

    $setup = '/settings/two-factor/authenticator/setup';

    return ['cases' => [
        $send('two-factor off', 'off', []),
        $send('email codes', 'email', []),
        $send('one recovery code', 'one-code', []),
        $send('authenticator', 'authenticator', []),
        $send('success and recovery codes', 'email', [
            'success' => 'Two-factor authentication has been enabled.',
            'recovery_codes' => ['AAAAA-BBBBB', 'CCCCC-DDDDD', 'EEEEE-FFFFF'],
        ]),
        $send('flashed error', 'off', ['error' => 'Enter your password again to set up an authenticator app.']),
        $send('account errors', 'off', [
            'errors' => ['account' => [
                'name' => ['The name field is required.'],
                'email' => ['The email has already been taken.'],
                'current_password' => ['That is not your current password.'],
            ]],
            'old' => ['name' => 'Typed <&> "name"', 'email' => 'typed@example.test'],
        ]),
        $send('account errors with array old input', 'off', [
            'errors' => ['account' => ['name' => ['The name field must be a string.']]],
            'old' => ['name' => ['x'], 'email' => ['y']],
        ]),
        $send('account errors with no old input', 'off', ['errors' => ['account' => ['name' => ['The name field is required.']]]]),
        $send('password errors', 'email', ['errors' => ['password' => [
            'current_password' => ['That is not your current password.'],
            'password' => ['The password field must be at least 8 characters.'],
        ]]]),
        $send('log out other devices error', 'email', ['errors' => ['logout_others' => [
            'password' => ['That is not your current password.'],
        ]]]),
        $send('enable errors', 'off', ['errors' => ['default' => [
            'password' => ['The password is incorrect.'],
            'method' => ['The selected method is invalid.'],
        ]]]),
        $send('disable error', 'authenticator', ['errors' => ['default' => ['password' => ['The password is incorrect.']]]]),
        $send('listed errors', 'off', ['errors' => ['default' => [
            'role' => ['You cannot change your own role.'],
            'invite' => ['That invite can no longer be resent.'],
        ]]]),
        $send('setup', 'off', ['setup' => true], $setup),
        $send('setup with a wrong code', 'off', [
            'setup' => true,
            'errors' => ['default' => ['code' => ['The provided code is invalid. Please try again.']]],
        ], $setup),
    ]];
});
