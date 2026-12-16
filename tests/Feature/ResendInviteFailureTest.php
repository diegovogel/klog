<?php

use App\Models\User;
use App\Models\UserInvite;
use App\Services\UserInviteService;
use Illuminate\Support\Facades\Exceptions;
use Illuminate\Support\Facades\Mail;
use Symfony\Component\Mailer\Exception\TransportException;

beforeEach(function () {
    $this->admin = User::factory()->admin()->create();
    $this->actingAs($this->admin)->withSession(['two_factor_confirmed' => true]);
});

describe('resending an invite when the mail fails', function () {
    it('shows the fixed text, reports the failure and hides its message', function (Throwable $failure) {
        Exceptions::fake();
        $user = User::factory()->create();
        UserInvite::factory()->for($user)->create();

        $this->mock(UserInviteService::class)
            ->shouldReceive('resend')
            ->once()
            ->andThrow($failure);

        $this->post(route('settings.users.resend-invite', $user))
            ->assertRedirect(route('settings'))
            ->assertSessionHasErrors(['invite' => 'Could not send the invitation. Check the mail configuration and try again.']);

        Exceptions::assertReported($failure::class);

        $this->get(route('settings'))
            ->assertSee('Could not send the invitation. Check the mail configuration and try again.')
            ->assertDontSee('10.0.0.5');
    })->with([
        'a mail transport failure' => [new TransportException('smtp at 10.0.0.5 refused AUTH')],
        'a plain runtime exception' => [new RuntimeException('SMTP outage at 10.0.0.5')],
    ]);

    it('still shows the refusal', function (Closure $invitee, string $message) {
        Mail::fake();

        $this->post(route('settings.users.resend-invite', $invitee()))
            ->assertSessionHasErrors(['invite' => $message]);
    })->with([
        'for a deactivated user' => [
            fn () => tap(User::factory()->deactivated()->create(), fn (User $user) => UserInvite::factory()->for($user)->create()),
            'Reactivate the user before resending their invite.',
        ],
        'for a user who was never invited' => [
            fn () => User::factory()->create(),
            'This user was not invited; cannot resend an invite.',
        ],
        'for an invite already accepted' => [
            fn () => tap(User::factory()->create(), fn (User $user) => UserInvite::factory()->for($user)->create(['accepted_at' => now()])),
            'User has already accepted their invite.',
        ],
    ]);
});
