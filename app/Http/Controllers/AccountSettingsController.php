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

        return redirect()->route('settings')
            ->with('success', 'Password updated.')
            ->withCookie(cookie()->forget('two_factor_remember'));
    }

    public function logOutOtherDevices(LogOutOtherDevicesRequest $request): RedirectResponse
    {
        $user = $request->user();

        // Rehashes the password, which voids every other device's remember cookie.
        Auth::logoutOtherDevices($request->validated('password'));

        // Backend-agnostic invalidation: bump the per-user session epoch and
        // keep the new value in this session, so EnsureUserActive logs out
        // every other one. The remember token is not cycled, so the cookie
        // the guard just re-issued for this device keeps working.
        $request->session()->put('auth.epoch', $user->revokeSessions());

        $currentToken = $request->cookie('two_factor_remember');
        $query = $user->rememberedDevices();

        if (is_string($currentToken) && $currentToken !== '') {
            $query->where('token_hash', '!=', hash('sha256', $currentToken));
        }

        $query->delete();

        return redirect()->route('settings')
            ->with('success', 'Other devices have been logged out.');
    }
}
