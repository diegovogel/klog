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
 */
function requestAsDevice(object $test, User $user, array $session): TestResponse
{
    $test->flushSession();
    Auth::forgetGuards();

    return $test->actingAs($user->fresh())
        ->withSession(['two_factor_confirmed' => true] + $session)
        ->get('/');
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
        $user->revokeSessions();
        $user->revokeSessions();
        $guard = Auth::guard('web');
        $recaller = $user->id.'|recaller-token|'.$guard->hashPasswordForCookie($user->fresh()->password);

        $this->withCookie($guard->getRecallerName(), $recaller)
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

        $this->flushSession();
        $this->actingAs($user->fresh())
            ->withSession(['two_factor_confirmed' => true] + $actingDevice)
            ->patch(route('settings.password.update'), [
                'current_password' => 'old-pass-123',
                'password' => 'new-secret-1234',
                'password_confirmation' => 'new-secret-1234',
            ])->assertRedirect(route('settings'));

        requestAsDevice($this, $user, $otherDevice)->assertRedirect(route('login'));
        $this->assertGuest();
    });

    it('keeps the acting session alive after a password change', function () {
        $user = User::factory()->create(['password' => 'old-pass-123']);
        $actingDevice = signInAndKeepSession($this, $user, 'old-pass-123');

        $this->actingAs($user->fresh())
            ->withSession(['two_factor_confirmed' => true] + $actingDevice)
            ->patch(route('settings.password.update'), [
                'current_password' => 'old-pass-123',
                'password' => 'new-secret-1234',
                'password_confirmation' => 'new-secret-1234',
            ])->assertRedirect(route('settings'))
            ->assertSessionHas('auth.epoch', 1);

        requestAsDevice($this, $user, session()->all())->assertSuccessful();
    });

    it('keeps the acting session alive after logging out other devices, and kills the others', function () {
        $user = User::factory()->create(['password' => 'password']);
        $otherDevice = signInAndKeepSession($this, $user, 'password');
        $actingDevice = signInAndKeepSession($this, $user, 'password');

        $this->actingAs($user->fresh())
            ->withSession(['two_factor_confirmed' => true] + $actingDevice)
            ->post(route('settings.log-out-other-devices'), ['password' => 'password'])
            ->assertRedirect(route('settings'))
            ->assertSessionHas('auth.epoch', 1);

        $actingDevice = session()->all();

        requestAsDevice($this, $user, $actingDevice)->assertSuccessful();
        requestAsDevice($this, $user, $otherDevice)->assertRedirect(route('login'));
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

describe('sessions from before the epoch', function () {
    it('kills a session without auth.epoch that predates session_invalidated_at, though the epoch never moved', function () {
        $user = User::factory()->create(['session_invalidated_at' => now()]);

        requestAsDevice($this, $user, ['auth.created_at' => now()->subMinute()->getTimestamp()])
            ->assertRedirect(route('login'));
        $this->assertGuest();
    });

    it('kills a session without auth.epoch stamped in the same second as the invalidation', function () {
        $user = User::factory()->create(['session_invalidated_at' => now()]);

        requestAsDevice($this, $user, ['auth.created_at' => now()->getTimestamp()])
            ->assertRedirect(route('login'));
    });

    it('keeps a session without auth.epoch stamped after the invalidation', function () {
        $user = User::factory()->create();
        $user->revokeSessions();

        requestAsDevice($this, $user, ['auth.created_at' => now()->addSecond()->getTimestamp()])
            ->assertSuccessful();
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

        $this->artisan('user:reset-password')
            ->expectsQuestion('Email', 'jane@example.com')
            ->expectsQuestion('New password', 'new-secret-1234')
            ->expectsQuestion('Confirm new password', 'new-secret-1234')
            ->assertSuccessful();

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
        $guard = Auth::guard('web');
        $recaller = $user->id.'|old-recaller|'.$guard->hashPasswordForCookie($user->password);

        $this->withCookie($guard->getRecallerName(), $recaller)->get('/')->assertSuccessful();

        $this->flushSession();
        Auth::forgetGuards();

        $this->artisan('user:reset-password')
            ->expectsQuestion('Email', 'jane@example.com')
            ->expectsQuestion('New password', 'new-secret-1234')
            ->expectsQuestion('Confirm new password', 'new-secret-1234')
            ->assertSuccessful();

        $this->withCookie($guard->getRecallerName(), $recaller)->get('/')->assertRedirect(route('login'));
    });
});
