<?php

use App\Enums\TwoFactorMethod;
use App\Logging\EmailLogHandler;
use App\Mail\ErrorOccurred;
use App\Models\AppSetting;
use App\Models\User;
use Illuminate\Database\QueryException;
use Illuminate\Mail\MailManager;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Mail;
use Monolog\Level;
use Monolog\LogRecord;
use Monolog\Processor\PsrLogMessageProcessor;
use Symfony\Component\Mailer\Exception\InvalidArgumentException;
use Symfony\Component\Mailer\Exception\TransportException;
use Symfony\Component\Mailer\Exception\UnexpectedResponseException;
use Symfony\Component\Mailer\SentMessage;
use Symfony\Component\Mailer\Transport\AbstractTransport;
use Symfony\Component\Mime\Address;
use Symfony\Component\Mime\Exception\RfcComplianceException;

function makeLogRecord(Level $level = Level::Error, string $message = 'Test error', array $context = []): LogRecord
{
    return new LogRecord(
        datetime: new DateTimeImmutable,
        channel: 'test',
        level: $level,
        message: $message,
        context: $context,
    );
}

function failedQuery(string $value): QueryException
{
    try {
        DB::select('select * from nowhere where token = ?', [$value]);
    } catch (QueryException $e) {
        return $e;
    }
}

describe('EmailLogHandler', function () {
    beforeEach(function () {
        Mail::fake();
        Cache::flush();
        config()->set('klog.maintainer_email', null);
    });

    describe('sending error emails', function () {
        it('sends an email when an error is logged', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) {
                return $mail->hasTo('admin@example.com')
                    && $mail->errorMessage === 'Test error'
                    && $mail->errorLevel === 'Error';
            });
        });

        it('does not send for warning-level logs', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(Level::Warning));

            Mail::assertNothingSent();
        });

        it('does not send for info-level logs', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(Level::Info));

            Mail::assertNothingSent();
        });

        it('sends for critical-level logs', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(Level::Critical, 'Critical failure'));

            Mail::assertSent(ErrorOccurred::class);
        });

        it('sends for emergency-level logs', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(Level::Emergency, 'Emergency failure'));

            Mail::assertSent(ErrorOccurred::class);
        });

        it('includes stack trace when exception is in context', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');
            $exception = new RuntimeException('Boom');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(message: 'Error with trace', context: ['exception' => $exception]));

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) {
                return $mail->stackTrace !== null;
            });
        });

        it('sends email to MAINTAINER_EMAIL when configured', function () {
            config()->set('klog.maintainer_email', 'maintainer@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) {
                return $mail->hasTo('maintainer@example.com');
            });
        });
    });

    describe('recipient fallback', function () {
        it('falls back to the first user when no maintainer configured', function () {
            User::factory()->create(['email' => 'user1@example.com']);
            User::factory()->create(['email' => 'user2@example.com']);

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) {
                return $mail->hasTo('user1@example.com');
            });
        });

        it('saves the successful recipient to app_settings under the auto-discovery key', function () {
            User::factory()->create(['email' => 'user1@example.com']);

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            // Stored under the auto-discovery key (not the admin-configured one)
            // so it doesn't override an env-set MAINTAINER_EMAIL.
            expect(AppSetting::getValue('maintainer_email_autodiscovered'))->toBe('user1@example.com');
            expect(AppSetting::getValue('maintainer_email'))->toBeNull();
        });

        it('uses stored setting on subsequent errors', function () {
            AppSetting::setValue('maintainer_email', 'stored@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) {
                return $mail->hasTo('stored@example.com');
            });
        });

        it('does not crash when no recipients are available', function () {
            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            Mail::assertNothingSent();
        });

        it('does not save maintainer when using env var', function () {
            config()->set('klog.maintainer_email', 'env@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord());

            expect(AppSetting::getValue('maintainer_email'))->toBeNull();
        });
    });

    describe('a refused address', function () {
        it('is not carried into the next send', function () {
            $transport = new class extends AbstractTransport
            {
                /** @var list<list<string>> */
                public array $attempts = [];

                protected function doSend(SentMessage $message): void
                {
                    $recipients = array_map(fn ($to) => $to->getAddress(), $message->getEnvelope()->getRecipients());
                    $this->attempts[] = $recipients;

                    if (array_intersect($recipients, ['env@example.com', 'user1@example.com']) !== []) {
                        throw new TransportException('Recipient refused');
                    }
                }

                public function __toString(): string
                {
                    return 'refusing://';
                }
            };

            Mail::swap(new MailManager(app()));
            Mail::extend('refusing', fn () => $transport);
            config()->set('mail.mailers.refusing', ['transport' => 'refusing']);
            config()->set('mail.default', 'refusing');
            config()->set('klog.maintainer_email', 'env@example.com');
            User::factory()->create(['email' => 'user1@example.com']);
            User::factory()->create(['email' => 'user2@example.com']);

            (new EmailLogHandler)->handle(makeLogRecord());

            expect($transport->attempts)->toBe([
                ['env@example.com'],
                ['user1@example.com'],
                ['user2@example.com'],
            ])->and(AppSetting::getValue('maintainer_email_autodiscovered'))->toBe('user2@example.com');
        });

        it('passes over an address the mailer cannot use', function () {
            $transport = new class extends AbstractTransport
            {
                /** @var list<string> */
                public array $attempts = [];

                protected function doSend(SentMessage $message): void
                {
                    $recipient = $message->getEnvelope()->getRecipients()[0]->getAddress();
                    $this->attempts[] = $recipient;

                    // As SmtpTransport does without SMTPUTF8.
                    if (str_starts_with($recipient, 'zoë')) {
                        throw new InvalidArgumentException('Invalid addresses: non-ASCII characters not supported in local-part of email.');
                    }
                }

                public function __toString(): string
                {
                    return 'picky://';
                }
            };

            Mail::swap(new MailManager(app()));
            Mail::extend('picky', fn () => $transport);
            config()->set('mail.mailers.picky', ['transport' => 'picky']);
            config()->set('mail.default', 'picky');
            config()->set('klog.maintainer_email', 'not an address');

            // As only a hand edit or an import leaves them.
            foreach (['name(note)@example.test', '', "tab\t@example.test", 'zoë@example.test', 'user@example.com'] as $email) {
                User::factory()->create(['email' => $email]);
            }

            (new EmailLogHandler)->handle(makeLogRecord());

            expect($transport->attempts)->toBe(['zoë@example.test', 'user@example.com'])
                ->and(AppSetting::getValue('maintainer_email_autodiscovered'))->toBe('user@example.com');
        });
    });

    describe('what is left out of the mail', function () {
        beforeEach(function () {
            config()->set('klog.maintainer_email', 'admin@example.com');
        });

        it('mails a database error without its SQL and bound values', function (Closure $wrap, string $suffix, string $words = '%s') {
            $query = failedQuery('bound-secret');
            $exception = $wrap($query);

            (new EmailLogHandler)->handle(makeLogRecord(
                message: sprintf($words, $exception->getMessage()),
                context: ['exception' => $exception],
            ));

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) use ($query, $suffix, $words) {
                return $mail->errorMessage === sprintf($words, $query->getPrevious()->getMessage().$suffix)
                    && ! str_contains($mail->envelope()->subject, 'Connection')
                    && ! str_contains($mail->render(), 'bound-secret');
            });
        })->with([
            'thrown as it is' => [fn (QueryException $e) => $e, ''],
            'wrapped twice, as a view error is' => [
                fn (QueryException $e) => new RuntimeException(
                    $e->getMessage().' (View: page) (again)',
                    previous: new RuntimeException($e->getMessage().' (View: page)', previous: $e),
                ),
                ' (View: page) (again)',
            ],
            'named twice in words of its own' => [fn (QueryException $e) => $e, '', 'Save failed: %1$s / %1$s'],
        ]);

        it('mails an error as it was logged when its text looks like a log placeholder', function () {
            $log = tempnam(sys_get_temp_dir(), 'klog-test-');
            config()->set('logging.default', 'stack');
            config()->set('logging.channels.stack.channels', ['single', 'email']);
            config()->set('logging.channels.single.path', $log);
            $this->actingAs(User::factory()->create());

            try {
                $query = failedQuery('{exception} {userId} bound-secret');
                report($query);
                report(new RuntimeException('Bad input {exception}'));
            } finally {
                unlink($log);
            }

            $mails = Mail::sent(ErrorOccurred::class);

            expect($mails->pluck('errorMessage')->all())
                ->toBe([$query->getPrevious()->getMessage(), 'Bad input {exception}'])
                ->and($mails[0]->render())->not->toContain('bound-secret');
        });

        it('lets no log channel rewrite a message', function () {
            foreach (config('logging.channels') as $channel) {
                expect($channel['replace_placeholders'] ?? false)->toBeFalse()
                    ->and($channel['processors'] ?? [])->not->toContain(PsrLogMessageProcessor::class);
            }
        });

        it('mails a mail error without the address it names', function (Closure $fail, string $expected) {
            $exception = $fail();

            (new EmailLogHandler)->handle(makeLogRecord(
                message: $exception->getMessage(),
                context: ['exception' => $exception],
            ));

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) use ($expected) {
                expect($mail->errorMessage)->toBe($expected);

                return true;
            });
        })->with([
            'a refused recipient' => [
                fn () => new UnexpectedResponseException(
                    'Expected response code "250/251/252" but got code "550", with message "550 5.1.1 <private@(note)example.test>: refused".', 550
                ),
                'Expected response code "250/251/252" but got code "550". The full error is in the server log.',
            ],
            'a refused recipient, inside a wrapper' => [
                fn () => new RuntimeException(
                    'Invite failed: got code "550", with message "550 no user "private one"". Try again.',
                    previous: new TransportException('got code "550", with message "550 no user "private one"".'),
                ),
                'Invite failed: got code "550". The full error is in the server log. Try again.',
            ],
            'a mail service that names the address itself' => [
                fn () => new TransportException('Request failed. Reason: private@example.test is not verified.'),
                TransportException::class.'. The full error is in the server log.',
            ],
            'a sign-in name that is an address' => [
                fn () => new TransportException('Sign-in failed for "private@example.test": got code "535", with message "535 no".'),
                TransportException::class.'. The full error is in the server log.',
            ],
            'no address' => [
                fn () => new TransportException('Connection to "mail.example.test:587" timed out.'),
                'Connection to "mail.example.test:587" timed out.',
            ],
            'an address the mailer cannot use' => [
                function () {
                    try {
                        new Address('name(note)@example.test');
                    } catch (RfcComplianceException $e) {
                        return $e;
                    }
                },
                'Email "[address]" does not comply with addr-spec of RFC 2822.',
            ],
        ]);

        it('still mails an error whose chain loops back on itself', function () {
            $inner = new RuntimeException('Inner');
            $outer = new RuntimeException('Outer', previous: $inner);
            (new ReflectionProperty(Exception::class, 'previous'))->setValue($inner, $outer);
            $limit = (int) ini_get('max_execution_time');
            set_time_limit(10);

            try {
                (new EmailLogHandler)->handle(makeLogRecord(message: 'Outer', context: ['exception' => $outer]));
            } finally {
                set_time_limit($limit);
            }

            Mail::assertSent(ErrorOccurred::class);
        });

        it('sends one mail for a failing query whatever its values', function () {
            $handler = new EmailLogHandler;

            foreach (['first', 'second'] as $value) {
                $exception = failedQuery($value);
                $handler->handle(makeLogRecord(message: $exception->getMessage(), context: ['exception' => $exception]));
            }

            Mail::assertSentCount(1);
        });

        it('mails the stack trace without arguments', function () {
            // The same throw with and without arguments in its trace: the mail
            // must read as PHP's own trace does without them.
            $before = ini_get('zend.exception_ignore_args');
            // php.ini-production sets this to 0, which hides an argument's text.
            $lengthBefore = ini_set('zend.exception_string_param_max_len', '15');
            $thrown = [];
            // A closure in an anonymous class, whose names hold null bytes.
            $job = new class
            {
                public function run(): void
                {
                    array_map(fn (string $password) => throw new RuntimeException('Save failed'), ['pw-secret']);
                }
            };

            try {
                foreach (['0', '1'] as $ignoreArgs) {
                    ini_set('zend.exception_ignore_args', $ignoreArgs);

                    try {
                        $job->run();
                    } catch (RuntimeException $e) {
                        $thrown[] = $e;
                    }
                }

                expect($thrown[0]->getTraceAsString())->toContain('pw-secret');
            } finally {
                ini_set('zend.exception_ignore_args', $before);
                ini_set('zend.exception_string_param_max_len', $lengthBefore);
            }

            [$withArguments, $without] = $thrown;
            expect($without->getTraceAsString())->toContain('[internal function]: ', '{main}');

            (new EmailLogHandler)->handle(makeLogRecord(message: 'Save failed', context: ['exception' => $withArguments]));

            // PHP prints an include's path even without arguments, as when
            // vendor/bin/pest includes the test runner.
            $expected = preg_replace("/\\b((?:include|require)(?:_once)?)\\('[^']*'\\)/", '$1()', $without->getTraceAsString());

            Mail::assertSent(ErrorOccurred::class, function (ErrorOccurred $mail) use ($expected) {
                expect($mail->stackTrace)->toBe($expected);

                return true;
            });
        });
    });

    describe('rate limiting', function () {
        it('sends only one email per error within the throttle window', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(message: 'Duplicate error'));
            $handler->handle(makeLogRecord(message: 'Duplicate error'));
            $handler->handle(makeLogRecord(message: 'Duplicate error'));

            Mail::assertSentCount(1);
        });

        it('sends separate emails for different error messages', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            $handler = new EmailLogHandler;
            $handler->handle(makeLogRecord(message: 'Error A'));
            $handler->handle(makeLogRecord(message: 'Error B'));

            Mail::assertSentCount(2);
        });
    });

    describe('a mailer that cannot be used', function () {
        it('does not fail the request whose error it was sending', function () {
            // The real mailer and log channel: a bad setting fails the code
            // mail and then the error mail about it, with no transport error.
            Mail::swap(new MailManager(app()));
            config()->set('mail.from.address', 'not-an-address');
            config()->set('logging.default', 'email');
            $user = User::factory()->create(['two_factor_method' => TwoFactorMethod::EMAIL, 'two_factor_confirmed_at' => now()]);
            $phpLog = tempnam(sys_get_temp_dir(), 'klog-test-');
            $before = ini_set('error_log', $phpLog);

            try {
                $this->actingAs($user)->get(route('two-factor.challenge'))->assertOk()
                    ->assertSee('The code could not be sent.');
                expect(file_get_contents($phpLog))->toContain('Klog could not send an error email: ', 'not-an-address');
            } finally {
                ini_set('error_log', $before);
                unlink($phpLog);
            }
        });
    });

    describe('infinite loop prevention', function () {
        it('does not recurse when sending email triggers logging', function () {
            config()->set('klog.maintainer_email', 'admin@example.com');

            // Simulate: the Mail facade's send triggers another error log
            // by using a fake that calls the handler recursively.
            $handler = new EmailLogHandler;
            $callCount = 0;

            Mail::shouldReceive('to')->andReturnUsing(function () use ($handler, &$callCount) {
                $callCount++;

                // Simulate the mail transport logging an error during send
                $handler->handle(makeLogRecord(message: 'Recursive error from mail'));

                // Return a mock that accepts send()
                $mock = Mockery::mock();
                $mock->shouldReceive('send')->once();

                return $mock;
            });

            $handler->handle(makeLogRecord(message: 'Original error'));

            // The handler should have been called twice (original + recursive)
            // but only one Mail::to() call should happen (the recursive one is blocked)
            expect($callCount)->toBe(1);
        });
    });
});
