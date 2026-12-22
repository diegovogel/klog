<?php

// settings_page.json: GET /settings and the authenticator setup page, for
// go/internal/web's templates and view models.
//
// Each case is one signed-in user and what its session holds, sent through the
// HTTP kernel. It records the HTML inside <main>. The Go test makes the same
// users and puts the same state in a session of its own, so data names them:
// each user's row, and for a case the flashed messages, the error bags, the old
// input, MAINTAINER_EMAIL and the app_settings rows.
// The authenticator add-on is not installed here, so a stand-in answers for
// it: the Go app has it built in (planned difference 1), and the setup page's
// QR code is drawn by each app its own way. The screenshots section differs by
// planned difference 2. The Go test cuts both from the comparison.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\AppSetting;
use App\Models\User;
use App\Models\UserInvite;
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
    $rows = [];
    // kind => [name, two-factor method, unused codes, role, deactivated, invite]
    foreach ([
        'off' => ['Golden off', null, 0, 'member', false, null],
        'email' => ['Golden email', 'email', 8, 'member', false, null],
        'one-code' => ['Golden one-code', 'email', 1, 'member', false, null],
        'authenticator' => ['Golden authenticator', 'authenticator', 2, 'member', false, null],
        'admin' => ['Golden admin', null, 0, 'admin', false, null],
        'invited' => ['Invited Ivy', null, 0, 'member', false, 'pending'],
        'expired' => ['Expired Ed', null, 0, 'admin', false, 'expired'],
        'accepted' => ['Accepted Ann <"A" & \'co\'>', null, 0, 'member', false, 'accepted'],
        'deactivated' => ['Gone Gus', null, 0, 'member', true, null],
        'left' => ["Left O'Brien", null, 0, 'member', true, 'pending'],
    ] as $kind => [$name, $method, $left, $role, $deactivated, $invite]) {
        $user = User::factory()->create(['name' => $name, 'email' => "{$kind}@example.test", 'role' => $role]);
        if ($method !== null) {
            $user->forceFill([
                'two_factor_method' => $method,
                'two_factor_confirmed_at' => Carbon::now(),
                'two_factor_recovery_codes' => $codes($left),
            ])->save();
        }
        if ($deactivated) {
            $user->forceFill(['deactivated_at' => Carbon::now()])->save();
        }
        if ($invite !== null) {
            $factory = UserInvite::factory()->for($user);
            match ($invite) {
                'pending' => $factory->create(),
                'expired' => $factory->expired()->create(),
                'accepted' => $factory->accepted()->create(),
            };
        }
        $users[$kind] = $user->fresh();
        $rows[] = [
            'id' => $user->id, 'kind' => $kind, 'name' => $name, 'email' => $user->email, 'role' => $role,
            'method' => (string) $method, 'codes' => $left, 'deactivated' => $deactivated, 'invite' => (string) $invite,
        ];
    }

    $send = function (string $name, string $kind, array $state, string $path = '/settings') use ($kernel, $users): array {
        config()->set('klog.maintainer_email', $state['env_maintainer'] ?? null);
        AppSetting::query()->delete();
        foreach ($state['settings'] ?? [] as $key => $value) {
            AppSetting::setValue($key, $value);
        }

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

    return ['users' => $rows, 'cases' => [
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
        $send('admin', 'admin', []),
        $send('admin success', 'admin', ['success' => 'Invitation sent.']),
        $send('admin maintainer from the environment', 'admin', ['env_maintainer' => 'env@example.test']),
        $send('admin saved maintainer and remember days', 'admin', [
            'env_maintainer' => 'env@example.test',
            'settings' => ['maintainer_email' => 'saved@example.test', 'two_factor_remember_days' => '7'],
        ]),
        $send('admin discovered maintainer', 'admin', [
            'settings' => ['maintainer_email_autodiscovered' => 'accepted@example.test'],
        ]),
        $send('admin discovered maintainer with a pending invite', 'admin', [
            'settings' => ['maintainer_email_autodiscovered' => 'invited@example.test'],
        ]),
        $send('admin discovered maintainer deactivated', 'admin', [
            'settings' => ['maintainer_email_autodiscovered' => 'deactivated@example.test'],
        ]),
        $send('admin listed errors', 'admin', ['errors' => ['default' => [
            'screenshots' => ['A screenshot operation is already in progress.'],
            'deactivate' => ['You cannot deactivate yourself.'],
            'role' => ['You cannot demote yourself.'],
            'invite' => ['This user was not invited; cannot resend an invite.'],
        ]]]),
        $send('admin refused invite', 'admin', [
            'errors' => ['invite' => [
                'name' => ['The name field is required.'],
                'email' => ['The email has already been taken.'],
                'role' => ['The selected role is invalid.'],
            ]],
            'old' => ['name' => 'Typed <&> "name"', 'email' => 'typed@example.test', 'role' => 'admin'],
        ]),
        $send('admin refused invite with array old input', 'admin', [
            'errors' => ['invite' => ['name' => ['The name field must be a string.']]],
            'old' => ['name' => ['x'], 'email' => ['y'], 'role' => ['admin']],
        ]),
        $send('admin refused invite without a role', 'admin', [
            'errors' => ['invite' => ['role' => ['The role field is required.']]],
            'old' => ['name' => 'Typed', 'email' => 'typed@example.test'],
        ]),
        $send('admin maintainer error', 'admin', [
            'env_maintainer' => 'env@example.test',
            'errors' => ['default' => ['maintainer_email' => ['The maintainer email field must be a valid email address.']]],
            'old' => ['maintainer_email' => 'nope'],
        ]),
        $send('admin maintainer error with array old input', 'admin', [
            'env_maintainer' => 'env@example.test',
            'errors' => ['default' => ['maintainer_email' => ['The maintainer email field must be a valid email address.']]],
            'old' => ['maintainer_email' => ['x']],
        ]),
        $send('admin remember days error', 'admin', [
            'errors' => ['default' => ['remember_days' => ['The remember days field must not be greater than 365.']]],
            'old' => ['remember_days' => '1000'],
        ]),
        $send('admin remember days error with array old input', 'admin', [
            'errors' => ['default' => ['remember_days' => ['The remember days field must be an integer.']]],
            'old' => ['remember_days' => ['5']],
        ]),
    ]];
});
