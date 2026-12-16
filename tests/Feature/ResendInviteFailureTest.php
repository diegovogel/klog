<?php

use App\Models\User;
use App\Models\UserInvite;
use App\Services\UserInviteService;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Mail;
use Symfony\Component\Mailer\Exception\TransportException;

beforeEach(function () {
    $this->admin = User::factory()->admin()->create(['password' => 'password']);
    $this->actingAs($this->admin)->withSession(['two_factor_confirmed' => true]);
});

describe('resending an invite when the mail fails', function () {
    it('shows the fixed text, logs the failure and hides the transport message', function () {
        $user = User::factory()->create();
        UserInvite::factory()->for($user)->create();

        $this->mock(UserInviteService::class)
            ->shouldReceive('resend')
            ->once()
            ->andThrow(new TransportException('smtp.internal.example refused AUTH'));

        Log::shouldReceive('error')
            ->atLeast()->once()
            ->withArgs(fn ($message) => str_contains((string) $message, 'smtp.internal.example refused AUTH'));
        Log::shouldReceive('channel', 'stack', 'debug', 'info', 'warning')->zeroOrMoreTimes()->andReturnSelf();

        $this->post(route('settings.users.resend-invite', $user))
            ->assertRedirect(route('settings'))
            ->assertSessionHasErrors(['invite' => 'Could not send the invitation. Check the mail configuration and try again.']);

        $this->get(route('settings'))
            ->assertSee('Could not send the invitation. Check the mail configuration and try again.')
            ->assertDontSee('smtp.internal.example');
    });

    it('hides the message of a plain runtime exception from the mailer', function () {
        $user = User::factory()->create();
        UserInvite::factory()->for($user)->create();

        $this->mock(UserInviteService::class)
            ->shouldReceive('resend')
            ->once()
            ->andThrow(new RuntimeException('SMTP outage at 10.0.0.5'));

        $this->post(route('settings.users.resend-invite', $user))
            ->assertSessionHasErrors(['invite' => 'Could not send the invitation. Check the mail configuration and try again.']);
    });

    it('still shows the refusal for a deactivated user', function () {
        Mail::fake();
        $user = User::factory()->deactivated()->create();
        UserInvite::factory()->for($user)->create();

        $this->post(route('settings.users.resend-invite', $user))
            ->assertSessionHasErrors(['invite' => 'Reactivate the user before resending their invite.']);
    });

    it('still shows the refusal for a user who was never invited', function () {
        Mail::fake();
        $user = User::factory()->create();

        $this->post(route('settings.users.resend-invite', $user))
            ->assertSessionHasErrors(['invite' => 'This user was not invited; cannot resend an invite.']);
    });

    it('still shows the refusal for an invite already accepted', function () {
        Mail::fake();
        $user = User::factory()->create();
        UserInvite::factory()->for($user)->create(['accepted_at' => now()]);

        $this->post(route('settings.users.resend-invite', $user))
            ->assertSessionHasErrors(['invite' => 'User has already accepted their invite.']);
    });
});
