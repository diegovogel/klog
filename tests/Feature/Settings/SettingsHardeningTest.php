<?php

use App\Enums\TwoFactorMethod;
use App\Enums\UserRole;
use App\Models\User;
use App\Models\UserInvite;
use App\Services\AuthenticatorService;
use App\Services\InviteRefusedException;
use App\Services\MaintainerResolverService;
use App\Services\TwoFactorService;
use App\Services\UserInviteService;
use Illuminate\Database\QueryException;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Exceptions;
use Illuminate\Support\Facades\Mail;
use Symfony\Component\Mailer\Exception\TransportException;

function fakeAuthenticator(): void
{
    $mock = Mockery::mock(AuthenticatorService::class);
    app()->instance(AuthenticatorService::class, $mock);
    $mock->shouldReceive('isAvailable')->andReturn(true);
    $mock->shouldReceive('generateSecret')->andReturn('NEWSECRET');
    $mock->shouldReceive('qrCodeUri')->andReturn('otpauth://totp/x');
    $mock->shouldReceive('generateQrCodeSvg')->andReturn('<svg></svg>');
    $mock->shouldReceive('verify')->andReturn(true);
}

describe('authenticator setup', function () {
    beforeEach(function () {
        fakeAuthenticator();
        $this->user = User::factory()->create(['password' => 'password']);
        $this->actingAs($this->user);
    });

    it('asks for the password before showing or confirming a secret', function () {
        $this->get(route('two-factor.authenticator.setup'))
            ->assertRedirect(route('settings'))
            ->assertSessionHas('error')
            ->assertSessionMissing('two_factor_setup_secret');

        $this->withSession(['two_factor_setup_secret' => 'OLDSECRET'])
            ->post(route('two-factor.authenticator.confirm'), ['code' => '123456'])
            ->assertRedirect(route('settings'))
            ->assertSessionHas('error');

        expect($this->user->fresh()->two_factor_method)->toBeNull();
    });

    it('stays open for ten minutes after the password', function () {
        $this->freezeSecond();
        $this->withSession(['two_factor_setup_secret' => 'OLDSECRET'])
            ->post(route('two-factor.enable'), ['method' => 'authenticator', 'password' => 'password'])
            ->assertSessionMissing('two_factor_setup_secret');

        $this->travel(10)->minutes();
        $this->get(route('two-factor.authenticator.setup'))->assertOk()->assertSee('NEWSECRET');

        $this->travel(1)->seconds();
        $this->get(route('two-factor.authenticator.setup'))->assertRedirect(route('settings'));
    });

    it('asks for the password again once confirmed', function () {
        $this->post(route('two-factor.enable'), ['method' => 'authenticator', 'password' => 'password']);
        $this->get(route('two-factor.authenticator.setup'));
        $this->post(route('two-factor.authenticator.confirm'), ['code' => '123456'])->assertSessionHas('success');

        $this->get(route('two-factor.authenticator.setup'))
            ->assertRedirect(route('settings'))
            ->assertSessionHas('error');
    });
});

describe('turning on two-factor', function () {
    beforeEach(function () {
        $this->user = User::factory()->create(['password' => 'password']);
        $this->actingAs($this->user);
    });

    it('shows the recovery codes after enabling email codes', function () {
        $this->followingRedirects()
            ->post(route('two-factor.enable'), ['method' => 'email', 'password' => 'password'])
            ->assertSee('Save your recovery codes');
    });

    it('shows the recovery codes after confirming an authenticator', function () {
        fakeAuthenticator();
        $this->post(route('two-factor.enable'), ['method' => 'authenticator', 'password' => 'password']);
        $this->get(route('two-factor.authenticator.setup'));

        $this->followingRedirects()
            ->post(route('two-factor.authenticator.confirm'), ['code' => '123456'])
            ->assertSee('Save your recovery codes');
    });
});

describe('a new session id', function () {
    beforeEach(function () {
        $this->user = User::factory()->create(['password' => 'password']);
        $this->actingAs($this->user);
        $this->old = str_repeat('a', 40);
        $this->withCookie(config('session.cookie'), $this->old);
    });

    it('follows a password change', function () {
        $this->patch(route('settings.password.update'), ['current_password' => 'password', 'password' => 'new-password', 'password_confirmation' => 'new-password'])
            ->assertSessionHas('success');

        expect(session()->getId())->not->toBe($this->old);
    });

    it('follows logging out other devices', function () {
        $this->post(route('settings.log-out-other-devices'), ['password' => 'password'])->assertSessionHas('success');

        expect(session()->getId())->not->toBe($this->old);
    });

    it('follows the password step of authenticator setup', function () {
        fakeAuthenticator();
        $this->post(route('two-factor.enable'), ['method' => 'authenticator', 'password' => 'password'])
            ->assertSessionHas('two_factor_setup_authorized_at');

        expect(session()->getId())->not->toBe($this->old);
    });

    it('follows regenerating the recovery codes', function () {
        $this->post(route('two-factor.recovery-codes'), ['password' => 'password'])->assertSessionHas('recovery_codes');

        expect(session()->getId())->not->toBe($this->old);
    });

    it('follows turning on two-factor', function () {
        $this->post(route('two-factor.enable'), ['method' => 'email', 'password' => 'password'])->assertSessionHas('success');

        expect(session()->getId())->not->toBe($this->old);
    });
});

it('answers an array where a password belongs with a validation message', function (string $method, string $route, array $data, string $bag, string $field) {
    $this->actingAs(User::factory()->create(['password' => 'password']));

    $this->{$method}(route($route), $data)
        ->assertRedirect()
        ->assertSessionHasErrorsIn($bag, [$field => 'The '.str_replace('_', ' ', $field).' field must be a string.']);
})->with([
    'account' => ['patch', 'settings.account.update', ['name' => 'A', 'email' => 'new@example.com', 'current_password' => ['x']], 'account', 'current_password'],
    'password' => ['patch', 'settings.password.update', ['current_password' => ['x'], 'password' => 'new-password', 'password_confirmation' => 'new-password'], 'password', 'current_password'],
    'log out others' => ['post', 'settings.log-out-other-devices', ['password' => ['x']], 'logout_others', 'password'],
    'enable' => ['post', 'two-factor.enable', ['method' => 'email', 'password' => ['x']], 'default', 'password'],
    'disable' => ['post', 'two-factor.disable', ['password' => ['x']], 'default', 'password'],
    'recovery codes' => ['post', 'two-factor.recovery-codes', ['password' => ['x']], 'regenerate', 'password'],
]);

it('renders the settings page when old input is an array', function (string $method, string $route, array $data) {
    $this->actingAs(User::factory()->create(['role' => UserRole::ADMIN, 'password' => 'password']));

    $this->followingRedirects()
        ->from(route('settings'))
        ->{$method}(route($route), $data)
        ->assertOk();
})->with([
    'account name' => ['patch', 'settings.account.update', ['name' => ['a'], 'email' => 'a@example.com']],
    'account email' => ['patch', 'settings.account.update', ['name' => 'A', 'email' => ['a']]],
    'invite name' => ['post', 'settings.users.invite', ['name' => ['a'], 'email' => 'b@example.com', 'role' => 'member']],
    'invite email' => ['post', 'settings.users.invite', ['name' => 'B', 'email' => ['a'], 'role' => 'member']],
    'maintainer email' => ['patch', 'settings.maintainer-email.update', ['maintainer_email' => ['a']]],
    'remember days' => ['patch', 'settings.two-factor-expiration.update', ['remember_days' => ['5']]],
]);

it('reports a failed role change or deactivation and shows a fixed text', function (string $method, string $route, array $data, string $key, string $text) {
    Exceptions::fake();
    $this->actingAs(User::factory()->create(['role' => UserRole::ADMIN]));
    $other = User::factory()->create();
    DB::unprepared("CREATE TRIGGER refuse BEFORE UPDATE ON users BEGIN SELECT RAISE(ABORT, 'secret detail'); END");

    $this->{$method}(route($route, $other), $data)
        ->assertRedirect(route('settings'))
        ->assertSessionHasErrors([$key => $text]);

    Exceptions::assertReported(QueryException::class);
})->with([
    'role' => ['patch', 'settings.users.role.update', ['role' => 'admin'], 'role', 'Could not change the role. Try again.'],
    'deactivate' => ['post', 'settings.users.deactivate', [], 'deactivate', 'Could not deactivate the user. Try again.'],
]);

it('ends a pending invite when the password is reset by hand', function () {
    Mail::fake();
    app(UserInviteService::class)->invite(['name' => 'N', 'email' => 'n@example.com', 'role' => UserRole::MEMBER]);

    $this->artisan('user:reset-password')
        ->expectsQuestion('Email', 'n@example.com')
        ->expectsQuestion('New password', 'new-password')
        ->expectsQuestion('Confirm new password', 'new-password')
        ->assertSuccessful();

    expect(UserInvite::count())->toBe(0);
    $this->travel(3)->days();
    app(UserInviteService::class)->purgeExpired();
    expect(User::where('email', 'n@example.com')->exists())->toBeTrue();
});

it('refuses a resend when the invite was accepted after the user was loaded', function () {
    Mail::fake();
    $service = app(UserInviteService::class);
    $invite = $service->invite(['name' => 'N', 'email' => 'n@example.com', 'role' => UserRole::MEMBER]);
    $user = $invite->user->load('invite');
    $service->accept(UserInvite::find($invite->id), 'N', 'new-password');

    expect(fn () => $service->resend($user))->toThrow(InviteRefusedException::class, 'User has already accepted their invite.');
});

it('refuses a resend when the user was deactivated after being loaded', function () {
    Mail::fake();
    $service = app(UserInviteService::class);
    $user = $service->invite(['name' => 'N', 'email' => 'n@example.com', 'role' => UserRole::MEMBER])->user;
    User::find($user->id)->deactivate();

    expect(fn () => $service->resend($user))->toThrow(InviteRefusedException::class, 'Reactivate the user before resending their invite.');
});

it('does not send error mail to a discovered address that no longer has a user', function (string $change) {
    config()->set('klog.maintainer_email', null);
    $user = User::factory()->create(['email' => 'found@example.com']);
    $service = app(MaintainerResolverService::class);
    $service->saveDiscoveredEmail('found@example.com');
    expect($service->resolve())->toBe('found@example.com');

    match ($change) {
        'deactivated' => $user->deactivate(),
        'changed their email' => $user->update(['email' => 'moved@example.com']),
        'has a pending invite' => UserInvite::factory()->create(['user_id' => $user->id]),
    };

    expect($service->resolve())->toBeNull();
})->with(['deactivated', 'changed their email', 'has a pending invite']);

it('does not print a database error as a role refusal', function () {
    User::factory()->create(['email' => 'm@example.com']);
    DB::unprepared("CREATE TRIGGER refuse BEFORE UPDATE ON users BEGIN SELECT RAISE(ABORT, 'secret detail'); END");

    expect(fn () => $this->artisan('user:change-role', ['email' => 'm@example.com', 'role' => 'admin'])->run())
        ->toThrow(QueryException::class);
});

it('keeps the recovery code form when the code cannot be mailed', function () {
    Exceptions::fake();
    Mail::shouldReceive('to')->andThrow(new TransportException('down'));
    $this->actingAs(User::factory()->create([
        'two_factor_method' => TwoFactorMethod::EMAIL,
        'two_factor_confirmed_at' => now(),
        'two_factor_recovery_codes' => TwoFactorService::hashRecoveryCodes(['AAAAA-BBBBB']),
    ]));
    $text = 'The code could not be sent. Use a recovery code, or try Resend code.';

    $this->get(route('two-factor.challenge'))->assertOk()
        ->assertSee($text)
        ->assertSee('id="toggle-recovery"', false)
        ->assertSee('action="'.route('two-factor.resend').'"', false)
        ->assertDontSee('A verification code has been sent');
    $this->post(route('two-factor.resend'))
        ->assertSessionHasErrors(['code' => 'The code could not be sent. Use a recovery code, or try again later.']);
    $this->post(route('two-factor.verify'), ['code' => 'aaaaa-bbbbb', 'recovery' => '1'])
        ->assertSessionHasNoErrors();

    expect(session('two_factor_confirmed'))->toBeTrue();
    Exceptions::assertReported(TransportException::class);
});
