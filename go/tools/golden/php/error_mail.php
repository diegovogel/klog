<?php

// error_mail.json: the error mail as PHP sends it, for go/internal/mail.
//
// render: ErrorOccurred's subject and HTML for fixed values.
//
// send: records logged to the "email" log channel (EmailLogHandler) over the
// migrated tables, with a transport that refuses the listed addresses. Each
// case records the recipients and level of every attempt, the two maintainer
// settings afterwards and whether each record's throttle key is set. The mail
// stamps Monolog's clock, which cannot be frozen, so only its form is checked.
//
// cleaned: the message mailed for an error that carries bound values or a mail
// server's reply. Go's error texts differ, so its test compares the parts the
// two share.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Mail\ErrorOccurred;
use App\Models\AppSetting;
use App\Models\User;
use App\Models\UserInvite;
use Illuminate\Database\QueryException;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Mail;
use Symfony\Component\Mailer\Exception\TransportException;
use Symfony\Component\Mailer\Exception\UnexpectedResponseException;
use Symfony\Component\Mailer\SentMessage;
use Symfony\Component\Mailer\Transport\AbstractTransport;
use Symfony\Component\Mime\Address;
use Symfony\Component\Mime\Exception\RfcComplianceException;

return golden_script(function (): array {
    if (config('mail.default') !== 'array' || config('app.url') !== 'http://localhost' || config('app.name') !== 'Klog') {
        throw new RuntimeException('the mailer, APP_URL or APP_NAME is not what the runner sets');
    }
    $code = Artisan::call('migrate', ['--force' => true]);
    if ($code !== 0) {
        throw new RuntimeException("migrate exited {$code}:\n".Artisan::output());
    }

    $render = [];
    $cases = [
        ['no trace', 'Klog', 'http://localhost', 'Error', 'Something broke', null],
        ['two line trace', 'Klog', 'http://localhost', 'Error', 'Something broke', "#0 /app/a.php(3): f()\n#1 {main}"],
        ['empty trace', 'Klog', 'http://localhost', 'Error', 'Something broke', ''],
        ['zero trace', 'Klog', 'http://localhost', 'Error', 'Something broke', '0'],
        ['escaping', 'Klog', 'http://localhost', 'Critical', "\"q\" 'a' + <b> & \u{00E9} \u{6F22}\u{5B57}", "at \"x\" <y> & 'z' + w"],
        ['app name to escape', "O'Brien \"<Family>\" & Co", 'https://klog.example.com:8443', 'Alert', 'Something broke', null],
        ['invalid utf-8', 'Klog', 'http://localhost', 'Emergency', "bad \xff\xfe end", "frame \xc3"],
        ['empty message', 'Klog', 'http://localhost', 'Error', '', null],
        ['long message', 'Klog', 'http://localhost', 'Error', str_repeat('long words ', 12), null],
        ['wide message', 'Klog', 'http://localhost', 'Error', str_repeat("\u{6F22}", 50), null],
        ['line breaks', 'Klog', 'http://localhost', 'Error', "first\r\nsecond\nthird\r", null],
    ];
    try {
        foreach ($cases as [$name, $app, $url, $level, $message, $trace]) {
            config()->set('app.name', $app);
            config()->set('app.url', $url);
            $mail = new ErrorOccurred($message, $level, '2026-01-15 12:00:00 UTC', $trace);
            $render[] = ['case' => $name, 'app_name' => $app, 'url' => $url, 'level' => $level,
                'message' => golden_str($message), 'trace' => golden_str($trace),
                'subject' => golden_str($mail->envelope()->subject), 'html' => golden_str($mail->render())];
        }
    } finally {
        config()->set('app.name', 'Klog');
        config()->set('app.url', 'http://localhost');
    }

    $transport = new class extends AbstractTransport
    {
        /** @var list<string> */
        public array $refused = [];

        /** @var list<array<string, mixed>> */
        public array $attempts = [];

        protected function doSend(SentMessage $message): void
        {
            $email = $message->getOriginalMessage();
            $to = array_map(fn ($a) => $a->getAddress(), $message->getEnvelope()->getRecipients());
            $html = (string) $email->getHtmlBody();
            $time = '#<p><strong>Time:</strong> \d{4}-\d\d-\d\d \d\d:\d\d:\d\d UTC</p>#';
            if (preg_match($time, $html) !== 1) {
                throw new RuntimeException('the mail has no UTC time');
            }
            preg_match('#<h2 style="color: \#dc2626;">(\w+) in Klog</h2>#', $html, $level);
            preg_match('#<p><strong>Message:</strong></p>\s*<pre[^>]*>(.*?)</pre>#s', $html, $text);
            $this->attempts[] = ['to' => $to, 'level' => $level[1], 'subject' => $email->getSubject(),
                'message' => html_entity_decode($text[1], ENT_QUOTES | ENT_HTML5, 'UTF-8')];
            if (array_intersect($to, $this->refused) !== []) {
                throw new TransportException('Recipient refused');
            }
        }

        public function __toString(): string
        {
            return 'refusing://';
        }
    };
    Mail::extend('refusing', fn () => $transport);
    config()->set('mail.mailers.refusing', ['transport' => 'refusing']);
    config()->set('mail.default', 'refusing');

    $reset = function () use ($transport): void {
        DB::table('user_invites')->delete();
        DB::table('users')->delete();
        DB::table('app_settings')->delete();
        Cache::flush();
        $transport->attempts = [];
        $transport->refused = [];
    };

    $user = fn (string $email, bool $deactivated = false, ?string $invite = null): array => compact('email', 'deactivated', 'invite');
    $error = fn (string $message = 'Something broke', string $level = 'error'): array => compact('level', 'message');
    $env = 'env@example.com';
    $u1 = $user('user1@example.com');
    $u2 = $user('user2@example.com');

    // name, env, stored, discovered, users, refused, logs
    $scenarios = [
        ['stored beats env', $env, 'stored@example.com', null, [$u1], [], [$error()]],
        ['empty stored falls to env', $env, '', null, [$u1], [], [$error()]],
        ['env beats discovered', $env, null, 'user1@example.com', [$u1], [], [$error()]],
        ['discovered is used', null, null, 'user2@example.com', [$u1, $u2], [], [$error()]],
        ['discovered no longer a user', null, null, 'gone@example.com', [$u1], [], [$error()]],
        ['deactivated and pending are skipped', null, null, 'user1@example.com',
            [$user('user1@example.com', true), $user('user2@example.com', false, 'pending'), $user('user3@example.com', false, 'accepted')], [], [$error()]],
        ['nobody', null, null, null, [], [], [$error()]],
        ['env refused then the users', $env, null, null, [$u1], [$env], [$error()]],
        ['first user refused', null, null, null, [$u1, $u2], ['user1@example.com'], [$error()]],
        ['every send refused', $env, null, null, [$u1], [$env, 'user1@example.com'], [$error(), $error()]],
        ['the configured address is a user too', 'user1@example.com', null, null, [$u1, $u2], ['user1@example.com'], [$error()]],
        ['same message twice', $env, null, null, [], [], [$error(), $error()]],
        ['two messages', $env, null, null, [], [], [$error('Error A'), $error('Error B')]],
        ['levels', $env, null, null, [], [], [$error('A', 'critical'), $error('B', 'alert'), $error('C', 'emergency')]],
        ['below error', $env, null, null, [], [], [$error('A', 'warning'), $error('B', 'notice'), $error('C', 'info'), $error('D', 'debug')]],
    ];

    $send = [];
    foreach ($scenarios as [$name, $envEmail, $stored, $discovered, $users, $refused, $logs]) {
        $reset();
        config()->set('klog.maintainer_email', $envEmail);
        foreach ($users as $spec) {
            $row = User::forceCreate(['name' => $spec['email'], 'email' => $spec['email'], 'password' => 'x',
                'deactivated_at' => $spec['deactivated'] ? now() : null]);
            if ($spec['invite'] !== null) {
                UserInvite::forceCreate(['user_id' => $row->id, 'token' => str_pad((string) $row->id, 64, 'x'),
                    'expires_at' => now()->addDays(2), 'accepted_at' => $spec['invite'] === 'accepted' ? now() : null]);
            }
        }
        if ($stored !== null) {
            AppSetting::setValue('maintainer_email', $stored);
        }
        if ($discovered !== null) {
            AppSetting::setValue('maintainer_email_autodiscovered', $discovered);
        }
        $transport->refused = $refused;
        foreach ($logs as $log) {
            Log::channel('email')->log($log['level'], $log['message']);
        }
        $send[] = ['case' => $name, 'env' => $envEmail, 'stored' => $stored, 'discovered' => $discovered,
            'users' => $users, 'refused' => $refused, 'logs' => $logs,
            'attempts' => $transport->attempts,
            'settings' => ['maintainer_email' => AppSetting::getValue('maintainer_email'),
                'maintainer_email_autodiscovered' => AppSetting::getValue('maintainer_email_autodiscovered')],
            'keys' => array_map(fn (array $log): bool => Cache::has('error_email:'.md5($log['message'])), $logs)];
    }

    $mailed = function (Throwable $e) use ($reset, $transport, $env): string {
        $reset();
        config()->set('klog.maintainer_email', $env);
        Log::channel('email')->error($e->getMessage(), ['exception' => $e]);
        if (count($transport->attempts) !== 1) {
            throw new RuntimeException('expected one mail');
        }

        return $transport->attempts[0]['message'];
    };
    try {
        DB::select('select * from nowhere where token = ?', ['bound-secret']);
        throw new RuntimeException('the query did not fail');
    } catch (QueryException $query) {
    }
    try {
        new Address('name(note)@example.test');
        throw new RuntimeException('the address was accepted');
    } catch (RfcComplianceException $address) {
    }

    return [
        'render' => $render,
        'send' => $send,
        'cleaned' => [
            'query' => ['mailed' => $mailed($query), 'value' => 'bound-secret'],
            'refused_recipient' => ['mailed' => $mailed(new UnexpectedResponseException(
                'Expected response code "250/251/252" but got code "550", with message "550 5.1.1 <private@example.test>: refused".', 550))],
            'unusable_address' => ['mailed' => $mailed($address)],
        ],
    ];
});
