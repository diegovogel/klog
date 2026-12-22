<?php

namespace App\Http\Controllers;

use App\Enums\TwoFactorMethod;
use App\Services\AuthenticatorService;
use App\Services\TwoFactorService;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Illuminate\Http\Response;
use Illuminate\Validation\Rule;

class TwoFactorSettingsController extends Controller
{
    private const SETUP_AUTHORIZED_KEY = 'two_factor_setup_authorized_at';

    private const SETUP_AUTHORIZED_SECONDS = 600;

    public function __construct(
        private TwoFactorService $twoFactorService,
        private AuthenticatorService $authenticatorService,
    ) {}

    public function enable(Request $request): RedirectResponse
    {
        $request->validate([
            'method' => ['required', Rule::in(TwoFactorMethod::values())],
            'password' => ['bail', 'required', 'string', 'current_password'],
        ]);

        $method = TwoFactorMethod::from($request->input('method'));

        if ($method === TwoFactorMethod::AUTHENTICATOR) {
            if (! $this->authenticatorService->isAvailable()) {
                return back()->withErrors(['method' => 'Authenticator app is not available.']);
            }

            // The password was just checked: setup and confirm accept that
            // for ten minutes, with a secret nobody has seen yet. The new id
            // keeps that from a copy of the old cookie.
            $request->session()->migrate(true);
            $request->session()->forget('two_factor_setup_secret');
            $request->session()->put(self::SETUP_AUTHORIZED_KEY, now()->getTimestamp());

            return redirect()->route('two-factor.authenticator.setup');
        }

        $recoveryCodes = $this->twoFactorService->enable($request->user(), $method);
        $this->passChallenge($request);

        return redirect()->route('settings')
            ->with('recovery_codes', $recoveryCodes)
            ->with('success', 'Two-factor authentication has been enabled.');
    }

    public function disable(Request $request): RedirectResponse
    {
        $request->validate([
            'password' => ['bail', 'required', 'string', 'current_password'],
        ]);

        $this->twoFactorService->disable($request->user());

        return redirect()->route('settings')
            ->with('success', 'Two-factor authentication has been disabled.')
            ->withCookie(cookie()->forget('two_factor_remember'));
    }

    public function regenerateRecoveryCodes(Request $request): RedirectResponse
    {
        // Its own bag: the disable form's password field has the same name.
        $request->validateWithBag('regenerate', [
            'password' => ['bail', 'required', 'string', 'current_password'],
        ]);

        $codes = TwoFactorService::generateRecoveryCodes();

        $request->user()->update([
            'two_factor_recovery_codes' => TwoFactorService::hashRecoveryCodes($codes),
        ]);

        // A copy of the old cookie must not get to read the flashed codes.
        $request->session()->migrate(true);

        return redirect()->route('settings')
            ->with('recovery_codes', $codes)
            ->with('success', 'Recovery codes have been regenerated.');
    }

    public function showAuthenticatorSetup(Request $request): Response|RedirectResponse
    {
        if (! $this->authenticatorService->isAvailable()) {
            abort(404);
        }

        if (! $this->setupAuthorized($request)) {
            return $this->askForPasswordAgain();
        }

        $secret = $request->session()->get('two_factor_setup_secret')
            ?? $this->authenticatorService->generateSecret();

        $request->session()->put('two_factor_setup_secret', $secret);

        $qrCodeUri = $this->authenticatorService->qrCodeUri($request->user(), $secret);
        $qrCodeSvg = $this->authenticatorService->generateQrCodeSvg($qrCodeUri);

        // The page holds the secret, so the browser's history must not keep it.
        return response()->view('settings.two-factor-authenticator-setup', [
            'secret' => $secret,
            'qrCodeSvg' => $qrCodeSvg,
        ])->header('Cache-Control', 'no-store');
    }

    public function confirmAuthenticator(Request $request): RedirectResponse
    {
        $request->validate([
            'code' => ['required', 'string', 'size:6'],
        ]);

        if (! $this->setupAuthorized($request)) {
            return $this->askForPasswordAgain();
        }

        $secret = $request->session()->get('two_factor_setup_secret');

        if (! $secret || ! $this->authenticatorService->verify($secret, $request->input('code'))) {
            return back()->withErrors(['code' => 'The provided code is invalid. Please try again.']);
        }

        $user = $request->user();
        $user->two_factor_secret = $secret;
        $user->save();

        $recoveryCodes = $this->twoFactorService->enable($user, TwoFactorMethod::AUTHENTICATOR);

        $request->session()->forget(['two_factor_setup_secret', self::SETUP_AUTHORIZED_KEY]);
        $this->passChallenge($request);

        return redirect()->route('settings')
            ->with('recovery_codes', $recoveryCodes)
            ->with('success', 'Authenticator app has been configured.');
    }

    /**
     * Whoever just turned 2FA on has proved the password, so this session does
     * not meet the challenge on its next request, which would drop the flashed
     * recovery codes. The id changes, so a copy of the old cookie does not
     * pass with it.
     */
    private function passChallenge(Request $request): void
    {
        $request->session()->migrate(true);
        $request->session()->put('two_factor_confirmed', true);
    }

    private function setupAuthorized(Request $request): bool
    {
        $at = $request->session()->get(self::SETUP_AUTHORIZED_KEY);

        return is_int($at) && now()->getTimestamp() - $at <= self::SETUP_AUTHORIZED_SECONDS;
    }

    private function askForPasswordAgain(): RedirectResponse
    {
        return redirect()->route('settings')
            ->with('error', 'Enter your password again to set up an authenticator app.');
    }
}
