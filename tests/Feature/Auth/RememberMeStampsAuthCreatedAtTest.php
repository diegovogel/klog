<?php

use App\Models\User;

it('stamps auth.created_at on fresh credential login', function () {
    $user = User::factory()->create(['password' => 'secret123']);

    $this->post('/login', [
        'email' => $user->email,
        'password' => 'secret123',
    ])->assertRedirect('/')
        ->assertSessionHas('auth.created_at');
});

it('lets a fresh recaller-restored session through after a prior invalidation epoch', function () {
    $user = User::factory()->create();

    // Pre-existing invalidation epoch (e.g. from a past log-out-others).
    $user->update(['session_invalidated_at' => now()->subHour()]);

    // A session with no auth.epoch, stamped after the invalidation, is kept by
    // the pre-epoch fallback in EnsureUserActive.
    $this->actingAs($user)->withSession([
        'two_factor_confirmed' => true,
        'auth.created_at' => now()->getTimestamp(),
    ]);

    $this->get('/')->assertSuccessful();
});
