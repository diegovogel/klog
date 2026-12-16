<?php

namespace App\Http\Middleware;

use App\Models\User;
use Closure;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Auth;
use Symfony\Component\HttpFoundation\Response;

class EnsureUserActive
{
    public function handle(Request $request, Closure $next): Response
    {
        $user = $request->user();

        if (! $user) {
            return $next($request);
        }

        if ($user->isDeactivated() || $this->sessionPredatesInvalidation($user, $request)) {
            // Not logout(): that cycles the user's remember token, which would void
            // the remember cookie "log out other devices" keeps for the acting
            // device. Every revocation already voids the other remember cookies
            // (a new token, or a rehashed password the cookie no longer matches).
            Auth::guard('web')->logoutCurrentDevice();
            $request->session()->invalidate();
            $request->session()->regenerateToken();

            return redirect()->route('login')
                ->withCookie(cookie()->forget('two_factor_remember'))
                ->withErrors(['email' => __('auth.failed')]);
        }

        return $next($request);
    }

    private function sessionPredatesInvalidation(User $user, Request $request): bool
    {
        $epoch = $request->session()->get('auth.epoch');

        if ($epoch !== null) {
            return (int) $epoch < $user->session_epoch;
        }

        // Fallback for sessions created before session_epoch existed, so the
        // deploy revives no revoked session. Remove it in a later release, once
        // SESSION_LIFETIME has passed since the deploy.
        if ($user->session_invalidated_at === null) {
            return false;
        }

        $createdAt = $request->session()->get('auth.created_at');

        return $createdAt === null
            || $createdAt <= $user->session_invalidated_at->getTimestamp();
    }
}
