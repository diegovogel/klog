<?php

// mail.json: the two mails of authentication as PHP sends them, for
// go/internal/mail (TwoFactorCode, UserInvited and the recipients).
//
// Each mail goes through the app's own code to the array mailer: the code
// mail through TwoFactorChallengeController's sendEmailCode (with
// TwoFactorService::issueEmailCode returning a fixed code), the invite
// through UserInviteService::invite (with Str::random fixed, so the token and
// link are stable). Each case records the recipients (address and display
// name, as Symfony holds them), the subject, the HTML body and whether a text
// body was set. APP_URL is http://localhost and APP_NAME Klog (the runner
// sets both); the console has no request, so the invite link uses APP_URL.
//
// The invite cases freeze now() twice: on a whole second the expiry prints
// "2 days from now"; with microseconds, as in production, the expiry read
// back in whole seconds is just under 2 days ahead and prints "1 day from
// now".

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Enums\TwoFactorMethod;
use App\Enums\UserRole;
use App\Http\Controllers\Auth\TwoFactorChallengeController;
use App\Models\User;
use App\Services\TwoFactorService;
use App\Services\UserInviteService;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Hash;
use Illuminate\Support\Str;
use Symfony\Component\Mime\Address;
use Symfony\Component\Mime\Email;

return golden_script(function (): array {
    if (config('mail.default') !== 'array' || config('app.url') !== 'http://localhost' || config('app.name') !== 'Klog') {
        throw new RuntimeException('the mailer, APP_URL or APP_NAME is not what the runner sets');
    }
    $code = Artisan::call('migrate', ['--force' => true]);
    if ($code !== 0) {
        throw new RuntimeException("migrate exited {$code}:\n".Artisan::output());
    }

    $transport = app('mailer')->getSymfonyTransport();
    $take = function () use ($transport): array {
        $sent = $transport->messages();
        if (count($sent) !== 1) {
            throw new RuntimeException('expected exactly one mail, got '.count($sent));
        }
        $email = $sent->first()->getOriginalMessage();
        $transport->flush();
        if (! $email instanceof Email) {
            throw new RuntimeException('not a Symfony Email');
        }
        $addresses = fn (array $list): array => array_map(
            fn (Address $a): array => ['address' => $a->getAddress(), 'name' => $a->getName()], $list);

        return [
            'to' => $addresses($email->getTo()),
            'cc' => $addresses($email->getCc()),
            'bcc' => $addresses($email->getBcc()),
            'subject' => $email->getSubject(),
            'html' => golden_str((string) $email->getHtmlBody()),
            'has_text' => $email->getTextBody() !== null,
        ];
    };

    $twoFactor = [];
    foreach ([['Ada Lovelace', 'ada@example.com', '012345'], ["Zo\u{00EB} O'Brien <b>", 'zoe@example.com', '987654']] as [$name, $address, $fixed]) {
        $user = User::forceCreate([
            'name' => $name,
            'email' => $address,
            'password' => Hash::make('password', ['rounds' => 4]),
            'two_factor_method' => TwoFactorMethod::EMAIL,
            'two_factor_confirmed_at' => now(),
        ]);
        $service = new class($fixed) extends TwoFactorService
        {
            public function __construct(private string $fixed) {}

            public function issueEmailCode(User $user): string
            {
                return $this->fixed;
            }
        };
        app()->instance(TwoFactorService::class, $service);
        $controller = app(TwoFactorChallengeController::class);
        (fn () => $this->sendEmailCode($user))->call($controller);
        $twoFactor[] = ['name' => $name, 'code' => $fixed] + $take();
    }

    $invites = [];
    $cases = [
        ['whole second', '2026-12-16 12:00:00.000000', 'Grace Hopper', 'grace@example.com'],
        ['sub-second', '2026-12-16 12:00:00.250000', 'Grace Hopper', 'grace2@example.com'],
        ['name to escape', '2026-12-16 23:30:00.500000', "Zo\u{00EB} O'Brien <b>&</b>", 'zoe.invite@example.com'],
    ];
    try {
        foreach ($cases as $i => [$case, $now, $name, $address]) {
            Carbon::setTestNow(Carbon::createFromFormat('Y-m-d H:i:s.u', $now, 'UTC'));
            $n = 0;
            Str::createRandomStringsUsing(function (int $length) use ($i, &$n): string {
                $out = '';
                for ($j = 0; strlen($out) < $length; $j++) {
                    $out .= hash('sha256', "mail.json random {$i} {$n} {$j}");
                }
                $n++;

                return substr($out, 0, $length);
            });
            $invite = app(UserInviteService::class)->invite(['name' => $name, 'email' => $address, 'role' => UserRole::MEMBER]);
            $invites[] = ['case' => $case, 'now' => $now, 'name' => $name, 'token' => $invite->token,
                'expires_at' => $invite->fresh()->expires_at->format('Y-m-d H:i:s')] + $take();
        }
    } finally {
        Carbon::setTestNow();
        Str::createRandomStringsNormally();
    }

    return ['two_factor_code' => $twoFactor, 'user_invited' => $invites];
});
