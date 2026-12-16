<?php

use App\Models\User;
use Illuminate\Auth\Events\Validated;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Hash;
use Illuminate\Testing\TestResponse;

beforeEach(function () {
    Carbon::setTestNow(Carbon::now()->startOfSecond());
});

afterEach(function () {
    Carbon::setTestNow();
});

/**
 * Signs in through the login form and returns the session it left behind, so
 * a test can come back to it later as one of several devices.
 *
 * @return array<string, mixed>
 */
function signInAndKeepSession(object $test, User $user, string $password): array
{
    $test->post('/login', ['email' => $user->email, 'password' => $password])
        ->assertRedirect('/');

    $session = session()->all();
    $test->flushSession();
    Auth::forgetGuards();

    return $session;
}

/**
 * Sends a request as the device that holds $session, with the user loaded
 * from the database as the guard would load it.
 *
 * @param  array<string, mixed>  $session
 * @param  array<string, mixed>  $data
 */
function requestAsDevice(object $test, User $user, array $session, string $method = 'get', string $uri = '/', array $data = []): TestResponse
{
    $test->flushSession();
    Auth::forgetGuards();

    return $test->actingAs($user->fresh())
        ->withSession(['two_factor_confirmed' => true] + $session)
        ->{$method}($uri, $data);
}

function changePasswordAsDevice(object $test, User $user, array $session): TestResponse
{
    return requestAsDevice($test, $user, $session, 'patch', route('settings.password.update'), [
        'current_password' => 'old-pass-123',
        'password' => 'new-secret-1234',
        'password_confirmation' => 'new-secret-1234',
    ]);
}

/**
 * The remember-me cookie value SessionGuard writes (its createRecaller is protected).
 */
function recallerCookie(User $user, string $token): string
{
    return $user->id.'|'.$token.'|'.Auth::guard('web')->hashPasswordForCookie($user->fresh()->password);
}

function resetPasswordWithArtisan(object $test, string $email): void
{
    $test->artisan('user:reset-password')
        ->expectsQuestion('Email', $email)
        ->expectsQuestion('New password', 'new-secret-1234')
        ->expectsQuestion('Confirm new password', 'new-secret-1234')
        ->assertSuccessful();
}

describe('login', function () {
    it('stores the epoch of the row it authenticated', function () {
        $user = User::factory()->create(['password' => 'secret123']);
        $user->revokeSessions();
        $user->revokeSessions();

        $this->post('/login', ['email' => $user->email, 'password' => 'secret123'])
            ->assertRedirect('/')
            ->assertSessionHas('auth.epoch', 2);
    });

    it('stores the epoch of the row a remember cookie authenticated', function () {
        $user = User::factory()->create(['remember_token' => 'recaller-token']);
        $user->revokeSessions(everyDevice: false);
        $user->revokeSessions(everyDevice: false);
        $this->withCookie(Auth::guard('web')->getRecallerName(), recallerCookie($user, 'recaller-token'))
            ->get('/')
            ->assertSuccessful()
            ->assertSessionHas('auth.epoch', 2);
    });

    it('keeps the checked row epoch when a revocation races the login, so the session dies at its next request', function () {
        $user = User::factory()->create(['password' => 'secret123']);

        // The revocation commits after the password was checked and before
        // the Login event stores the epoch.
        Event::listen(Validated::class, function (Validated $event) {
            User::findOrFail($event->user->getAuthIdentifier())->revokeSessions();
        });

        $session = signInAndKeepSession($this, $user, 'secret123');

        expect($session['auth']['epoch'])->toBe(0)
            ->and($user->fresh()->session_epoch)->toBe(1);

        requestAsDevice($this, $user, $session)->assertRedirect(route('login'));
        $this->assertGuest();
    });
});

describe('revocation', function () {
    it('kills a session created in the same second as another session revokes', function () {
        $user = User::factory()->create(['password' => 'old-pass-123']);

        $otherDevice = signInAndKeepSession($this, $user, 'old-pass-123');
        $actingDevice = signInAndKeepSession($this, $user, 'old-pass-123');

        changePasswordAsDevice($this, $user, $actingDevice)->assertRedirect(route('settings'));

        requestAsDevice($this, $user, $otherDevice)->assertRedirect(route('login'));
        $this->assertGuest();
    });

    it('keeps the acting session alive after a password change', function () {
        $user = User::factory()->create(['password' => 'old-pass-123']);
        $actingDevice = signInAndKeepSession($this, $user, 'old-pass-123');

        changePasswordAsDevice($this, $user, $actingDevice)
            ->assertRedirect(route('settings'))
            ->assertSessionHas('auth.epoch', 1);

        requestAsDevice($this, $user, session()->all())->assertSuccessful();
    });

    it('keeps the acting session alive after logging out other devices, and kills the others', function () {
        $user = User::factory()->create(['password' => 'password']);
        $otherDevice = signInAndKeepSession($this, $user, 'password');
        $actingDevice = signInAndKeepSession($this, $user, 'password');

        requestAsDevice($this, $user, $actingDevice, 'post', route('settings.log-out-other-devices'), ['password' => 'password'])
            ->assertRedirect(route('settings'))
            ->assertSessionHas('auth.epoch', 1);

        $actingDevice = session()->all();

        requestAsDevice($this, $user, $actingDevice)->assertSuccessful();
        requestAsDevice($this, $user, $otherDevice)->assertRedirect(route('login'));
    });

    it('keeps the acting device remember cookie working after a logged-out device makes a request', function () {
        $user = User::factory()->create(['password' => 'password', 'remember_token' => 'acting-token']);
        $otherDevice = signInAndKeepSession($this, $user, 'password');
        $actingDevice = signInAndKeepSession($this, $user, 'password');

        requestAsDevice($this, $user, $actingDevice, 'post', route('settings.log-out-other-devices'), ['password' => 'password'])
            ->assertRedirect(route('settings'));

        requestAsDevice($this, $user, $otherDevice)->assertRedirect(route('login'));

        $this->flushSession();
        Auth::forgetGuards();
        $this->withCookie(Auth::guard('web')->getRecallerName(), recallerCookie($user, 'acting-token'))
            ->get('/')
            ->assertSuccessful();
    });

    it('increments the epoch in the same update that writes session_invalidated_at', function () {
        $user = User::factory()->create();

        expect($user->revokeSessions())->toBe(1)
            ->and($user->revokeSessions())->toBe(2);

        $fresh = $user->fresh();
        expect($fresh->session_epoch)->toBe(2)
            ->and($fresh->session_invalidated_at->getTimestamp())->toBe(now()->getTimestamp())
            ->and($user->session_epoch)->toBe(2)
            ->and($user->isDirty())->toBeFalse();
    });

    it('kills every session of a deactivated user, even one created in the same second', function () {
        $user = User::factory()->create(['password' => 'secret123']);
        $device = signInAndKeepSession($this, $user, 'secret123');

        $user->fresh()->deactivate();
        $user->fresh()->reactivate();

        expect($user->fresh()->session_epoch)->toBe(1);

        requestAsDevice($this, $user, $device)->assertRedirect(route('login'));
        $this->assertGuest();
    });
});

describe('user:reset-password', function () {
    it('kills existing sessions, remember cookies and remembered devices', function () {
        $user = User::factory()->create([
            'email' => 'jane@example.com',
            'password' => 'old-pass-123',
            'remember_token' => 'old-recaller',
        ]);
        $user->rememberedDevices()->create([
            'token_hash' => hash('sha256', 'device-token'),
            'expires_at' => now()->addDays(10),
        ]);
        $device = signInAndKeepSession($this, $user, 'old-pass-123');

        resetPasswordWithArtisan($this, 'jane@example.com');

        $fresh = $user->fresh();
        expect(Hash::check('new-secret-1234', $fresh->password))->toBeTrue()
            ->and($fresh->session_epoch)->toBe(1)
            ->and($fresh->session_invalidated_at)->not->toBeNull()
            ->and($fresh->getRememberToken())->not->toBe('old-recaller')
            ->and($fresh->rememberedDevices)->toHaveCount(0);

        requestAsDevice($this, $user, $device)->assertRedirect(route('login'));
        $this->assertGuest();
    });

    it('voids a remember cookie issued before the reset', function () {
        $user = User::factory()->create([
            'email' => 'jane@example.com',
            'password' => 'old-pass-123',
            'remember_token' => 'old-recaller',
        ]);
        $recallerName = Auth::guard('web')->getRecallerName();
        $recaller = recallerCookie($user, 'old-recaller');

        $this->withCookie($recallerName, $recaller)->get('/')->assertSuccessful();

        $this->flushSession();
        Auth::forgetGuards();

        resetPasswordWithArtisan($this, 'jane@example.com');

        $this->withCookie($recallerName, $recaller)->get('/')->assertRedirect(route('login'));
    });
});
