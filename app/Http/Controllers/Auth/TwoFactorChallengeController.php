<?php

namespace App\Http\Controllers\Auth;

use App\Enums\TwoFactorMethod;
use App\Http\Controllers\Controller;
use App\Http\Requests\Auth\TwoFactorChallengeRequest;
use App\Mail\TwoFactorCodeMail;
use App\Services\TwoFactorConfigService;
use App\Services\TwoFactorService;
use Illuminate\Http\RedirectResponse;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Mail;
use Illuminate\View\View;

class TwoFactorChallengeController extends Controller
{
    public function __construct(
        private TwoFactorService $twoFactorService,
        private TwoFactorConfigService $twoFactorConfig,
    ) {}

    public function show(Request $request): View|RedirectResponse
    {
        $user = $request->user();

        if (! $user->hasTwoFactorEnabled() || $request->session()->get('two_factor_confirmed')) {
            return redirect('/');
        }

        // A mail failure must not take the page with it: the recovery code
        // form on it is the way in while mail is down.
        $sendFailed = $user->usesTwoFactorMethod(TwoFactorMethod::EMAIL)
            && ! $this->sendEmailCode($user);

        return view('auth.two-factor-challenge', [
            'method' => $user->two_factor_method,
            'sendFailed' => $sendFailed,
            'rememberDays' => $this->twoFactorConfig->rememberDays(),
        ]);
    }

    public function verify(TwoFactorChallengeRequest $request): RedirectResponse
    {
        $user = $request->user();
        $isRecovery = $request->boolean('recovery');

        if ($this->twoFactorService->isRateLimited($user)) {
            return $this->refuse('Too many attempts. Please wait before trying again.', $isRecovery);
        }

        $code = $request->validated('code');

        $verified = $isRecovery
            ? $this->twoFactorService->verifyRecoveryCode($user, $code)
            : $this->twoFactorService->verify($user, $code);

        if (! $verified) {
            $this->twoFactorService->hitRateLimit($user);

            return $this->refuse('The provided code is invalid.', $isRecovery);
        }

        $this->twoFactorService->clearRateLimit($user);
        $request->session()->put('two_factor_confirmed', true);

        $response = redirect()->intended('/');

        if ($request->boolean('remember')) {
            $token = $this->twoFactorService->generateRememberToken($user);
            $days = $this->twoFactorConfig->rememberDays();

            $response->withCookie(cookie('two_factor_remember', $token, $days * 24 * 60));
        }

        return $response;
    }

    public function resend(Request $request): RedirectResponse
    {
        $user = $request->user();

        if ($user->hasTwoFactorEnabled()
            && $user->usesTwoFactorMethod(TwoFactorMethod::EMAIL)
            && ! $this->sendEmailCode($user)) {
            return back()->withErrors(['code' => 'The code could not be sent. Use a recovery code, or try again later.']);
        }

        return back()->with('status', 'A new code has been sent to your email.');
    }

    /**
     * Back to the form in the mode it was sent in: in the other mode the next
     * recovery code would be refused as a verification code.
     */
    private function refuse(string $message, bool $isRecovery): RedirectResponse
    {
        return back()->withInput(['recovery' => $isRecovery])->withErrors(['code' => $message]);
    }

    private function sendEmailCode($user): bool
    {
        $code = $this->twoFactorService->issueEmailCode($user);
        $ttl = config('klog.two_factor.email_code_ttl', 10);

        try {
            Mail::to($user)->send(new TwoFactorCodeMail($code, $ttl));
        } catch (\Throwable $e) {
            report($e);

            return false;
        }

        return true;
    }
}
