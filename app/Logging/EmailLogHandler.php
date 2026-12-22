<?php

namespace App\Logging;

use App\Mail\ErrorOccurred;
use App\Services\MaintainerResolverService;
use Illuminate\Database\QueryException;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Mail;
use Monolog\Handler\AbstractProcessingHandler;
use Monolog\Level;
use Monolog\LogRecord;
use Symfony\Component\Mailer\Exception\InvalidArgumentException as MailerArgumentException;
use Symfony\Component\Mailer\Exception\TransportExceptionInterface;
use Symfony\Component\Mime\Address;
use Symfony\Component\Mime\Exception\ExceptionInterface as MimeException;
use Symfony\Component\Mime\Exception\RfcComplianceException;

class EmailLogHandler extends AbstractProcessingHandler
{
    /**
     * Guard against infinite recursion. Static because the recursion
     * guard must be global even if the handler is instantiated multiple times.
     */
    private static bool $sending = false;

    private const THROTTLE_SECONDS = 900; // 15 minutes

    public function __construct(
        Level $level = Level::Error,
        bool $bubble = true,
    ) {
        parent::__construct($level, $bubble);
    }

    protected function write(LogRecord $record): void
    {
        if (self::$sending) {
            return;
        }

        // Keyed on the mailed text, so one failing query with other values
        // each time is one error.
        $message = $this->mailedMessage($record);
        $cacheKey = 'error_email:'.md5($message);

        try {
            if (Cache::has($cacheKey)) {
                return;
            }
        } catch (\Throwable) {
            // Cache may not be available during bootstrapping
        }

        self::$sending = true;

        try {
            $this->sendErrorEmail($record, $message);

            try {
                Cache::put($cacheKey, true, self::THROTTLE_SECONDS);
            } catch (\Throwable) {
                // Cache may not be available
            }
        } catch (\Throwable $e) {
            // A mailer that cannot be built must not turn a logged error into
            // a failed request. The other log channels have the error; why it
            // was not mailed goes to PHP's own log, as Log would recurse.
            error_log('Klog could not send an error email: '.$e->getMessage());
        } finally {
            self::$sending = false;
        }
    }

    private function sendErrorEmail(LogRecord $record, string $message): void
    {
        $resolver = app(MaintainerResolverService::class);
        $trace = $this->extractStackTrace($record);

        // A new one for each send: Mail::to() adds to a mailable's recipients,
        // so a reused one would still carry a refused address.
        $mailable = fn (): ErrorOccurred => new ErrorOccurred(
            errorMessage: $message,
            errorLevel: $record->level->name,
            occurredAt: $record->datetime->format('Y-m-d H:i:s T'),
            stackTrace: $trace,
        );

        $maintainerEmail = $resolver->resolve();
        if ($maintainerEmail !== null && $this->sent($maintainerEmail, $mailable())) {
            return;
        }

        foreach ($resolver->getUserEmailsInOrder() as $email) {
            if ($this->sent($email, $mailable())) {
                $resolver->saveDiscoveredEmail($email);

                return;
            }
        }
    }

    /**
     * False when this address did not get the mail and the next one is tried:
     * the server refused it, or the mailer cannot use it.
     */
    private function sent(?string $email, ErrorOccurred $mailable): bool
    {
        // Built here, by itself: the same exceptions from send() can mean a
        // broken sender, which no other recipient mends and which belongs in
        // PHP's log.
        try {
            $recipient = new Address((string) $email);
        } catch (MimeException) {
            return false;
        }

        try {
            Mail::to($email)->send($mailable);

            return true;
        } catch (TransportExceptionInterface) {
            return false;
        } catch (MailerArgumentException $e) {
            // A server without SMTPUTF8 cannot take this mailbox.
            if (! $recipient->hasUnicodeLocalpart()) {
                throw $e;
            }

            return false;
        }
    }

    /**
     * The record's message without the values an error in its chain carries,
     * also where a wrapper's message repeats it, as a view error's does.
     */
    private function mailedMessage(LogRecord $record): string
    {
        $message = $record->message;
        $seen = [];

        // A chain can loop back on itself.
        for ($e = $record->context['exception'] ?? null; $e instanceof \Throwable && ! isset($seen[spl_object_id($e)]); $e = $e->getPrevious()) {
            $seen[spl_object_id($e)] = true;
            $clean = $this->messageWithoutValues($e);
            if ($clean !== null) {
                $message = str_replace($e->getMessage(), $clean, $message);
            }
        }

        return $message;
    }

    /**
     * Null when the exception's own message can be mailed as it is.
     */
    private function messageWithoutValues(\Throwable $e): ?string
    {
        return match (true) {
            // The driver's text, without the SQL and its bound values.
            $e instanceof QueryException => $e->getPrevious()->getMessage(),
            // The mailer quotes an address it cannot use.
            $e instanceof RfcComplianceException => preg_replace('/".*"/s', '"[address]"', $e->getMessage()) ?? $e::class,
            $e instanceof TransportExceptionInterface => $this->withoutServerReply($e),
            default => null,
        };
    }

    /**
     * A mail server's reply names the address it refused, and an address can
     * hold spaces, quotes and comments, so the reply is cut, not searched.
     */
    private function withoutServerReply(TransportExceptionInterface $e): string
    {
        $message = $e->getMessage();
        $ownText = strstr($message, ', with message "', before_needle: true);
        $text = $ownText === false ? $message : $ownText.'.';

        if (str_contains($text, '@')) {
            $text = $e::class.'.';
        }

        return $text === $message ? $message : $text.' The full error is in the server log.';
    }

    /**
     * getTraceAsString() without the arguments, which can hold passwords and
     * bound values.
     */
    private function extractStackTrace(LogRecord $record): ?string
    {
        $exception = $record->context['exception'] ?? null;
        if (! $exception instanceof \Throwable) {
            return null;
        }

        $lines = [];
        foreach ($exception->getTrace() as $index => $frame) {
            $where = isset($frame['file']) ? "{$frame['file']}({$frame['line']})" : '[internal function]';
            // An anonymous class's name, also inside a closure's, goes on past a null byte.
            $class = explode("\0", $frame['class'] ?? '')[0];
            $function = explode("\0", $frame['function'])[0];
            $type = $frame['type'] ?? '';
            $lines[] = "#{$index} {$where}: {$class}{$type}{$function}()";
        }
        $lines[] = '#'.count($lines).' {main}';

        return implode("\n", $lines);
    }
}
