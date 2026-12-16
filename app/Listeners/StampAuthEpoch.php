<?php

namespace App\Listeners;

use Illuminate\Auth\Events\Login;

/**
 * Records which session epoch the current session was authenticated under.
 * EnsureUserActive treats the session as revoked once the user's
 * session_epoch has moved past it.
 *
 * Listening to the Login event covers both fresh credential logins and
 * Laravel's recaller-cookie ("remember me") flow: the SessionGuard fires
 * Login from both paths, so we don't need to stamp inside individual
 * controllers.
 */
class StampAuthEpoch
{
    public function handle(Login $event): void
    {
        if ($event->guard !== 'web') {
            return;
        }

        if (! request()->hasSession()) {
            return;
        }

        // $event->user is the row whose password hash or remember token was
        // just checked. Reading the epoch again here could pick up a
        // revocation that committed after that check and let a session
        // authenticated by the revoked credential survive it.
        request()->session()->put('auth.epoch', $event->user->session_epoch);

        // Not read while auth.epoch is set. It keeps these sessions alive if
        // the deploy is rolled back, since the previous release kills a session
        // without it once the user has a session_invalidated_at. Drop it
        // together with the pre-epoch fallback in EnsureUserActive.
        request()->session()->put('auth.created_at', now()->getTimestamp());
    }
}
