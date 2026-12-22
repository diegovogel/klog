<?php

namespace App\Http\Controllers;

use App\Http\Requests\Settings\LogOutOtherDevicesRequest;
use App\Http\Requests\Settings\UpdateAccountRequest;
use App\Http\Requests\Settings\UpdatePasswordRequest;
use Illuminate\Http\RedirectResponse;
use Illuminate\Support\Facades\Auth;

class AccountSettingsController extends Controller
{
    public function update(UpdateAccountRequest $request): RedirectResponse
    {
        $user = $request->user();
        $user->forceFill([
            'name' => $request->validated('name'),
            'email' => $request->validated('email'),
        ])->save();

        return redirect()->route('settings')->with('success', 'Account updated.');
    }

    public function updatePassword(UpdatePasswordRequest $request): RedirectResponse
    {
        // Every other session, remember-me cookie and remembered 2FA device
        // is revoked; this session keeps the new epoch and stays signed in.
        $epoch = $request->user()->changePassword($request->validated('password'));
        $request->session()->put('auth.epoch', $epoch);
        // A new id, so a copy of this browser's cookie dies with the rest.
        $request->session()->migrate(true);

        return redirect()->route('settings')
            ->with('success', 'Password updated.')
            ->withCookie(cookie()->forget('two_factor_remember'));
    }

    public function logOutOtherDevices(LogOutOtherDevicesRequest $request): RedirectResponse
    {
        $user = $request->user();

        // Rehashes the password, which voids every other device's remember cookie.
        Auth::logoutOtherDevices($request->validated('password'));

        // Bump the session epoch and keep the new value in this session, so
        // EnsureUserActive logs out every other one. The guard's rehash is a
        // separate write because only the guard can re-issue this device's
        // remember cookie; the token is not cycled so that cookie keeps working.
        $request->session()->put('auth.epoch', $user->revokeSessions(everyDevice: false));

        $currentToken = $request->cookie('two_factor_remember');
        $query = $user->rememberedDevices();

        if (is_string($currentToken) && $currentToken !== '') {
            $query->where('token_hash', '!=', hash('sha256', $currentToken));
        }

        $query->delete();

        // A new id, so a copy of this browser's cookie dies with the rest.
        $request->session()->migrate(true);

        return redirect()->route('settings')
            ->with('success', 'Other devices have been logged out.');
    }
}
