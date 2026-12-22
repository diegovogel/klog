<?php

namespace App\Http\Controllers;

use App\Models\User;
use App\Services\AuthenticatorService;
use App\Services\MaintainerResolverService;
use App\Services\ScreenshotFeatureService;
use App\Services\TwoFactorConfigService;
use Illuminate\Http\Request;
use Illuminate\Http\Response;
use Illuminate\View\View;

class SettingsController extends Controller
{
    public function __construct(
        private AuthenticatorService $authenticatorService,
        private MaintainerResolverService $maintainer,
        private TwoFactorConfigService $twoFactorConfig,
        private ScreenshotFeatureService $screenshots,
    ) {}

    public function show(Request $request): View|Response
    {
        $user = $request->user();
        $isAdmin = $user->isAdmin();

        $data = [
            'user' => $user,
            'isAdmin' => $isAdmin,
            'authenticatorAvailable' => $this->authenticatorService->isAvailable(),
        ];

        if ($isAdmin) {
            $data += [
                'maintainerEmail' => $this->maintainer->resolve(),
                'maintainerEmailFromEnv' => (string) config('klog.maintainer_email') !== '',
                'rememberDays' => $this->twoFactorConfig->rememberDays(),
                'screenshotsEnabled' => $this->screenshots->isEnabled(),
                'screenshotsInstalled' => $this->screenshots->isInstalled(),
                'screenshotsStatus' => $this->screenshots->status(),
                'users' => User::query()
                    ->with('invite')
                    ->orderBy('name')
                    ->get(),
            ];
        }

        $view = view('settings.index', $data);

        // Recovery codes show once, so the browser's history must not keep them.
        return $request->session()->has('recovery_codes')
            ? response($view)->header('Cache-Control', 'no-store')
            : $view;
    }
}
