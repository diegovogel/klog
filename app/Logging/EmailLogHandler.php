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
use Symfony\Component\Mailer\Exception\TransportExceptionInterface;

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
        if ($maintainerEmail !== null) {
            try {
                Mail::to($maintainerEmail)->send($mailable());

                return;
            } catch (TransportExceptionInterface) {
                // Fall through to user iteration
            }
        }

        $userEmails = $resolver->getUserEmailsInOrder();
        foreach ($userEmails as $email) {
            try {
                Mail::to($email)->send($mailable());
                $resolver->saveDiscoveredEmail($email);

                return;
            } catch (TransportExceptionInterface) {
                continue;
            }
        }
    }

    /**
     * The record's message without the SQL and bound values of a database
     * error: each QueryException in the chain gives way to the driver's own
     * text, also inside a wrapper's message such as a view error's.
     */
    private function mailedMessage(LogRecord $record): string
    {
        $message = $record->message;

        for ($e = $record->context['exception'] ?? null; $e instanceof \Throwable; $e = $e->getPrevious()) {
            if ($e instanceof QueryException && $e->getPrevious() !== null) {
                $message = str_replace($e->getMessage(), $e->getPrevious()->getMessage(), $message);
            }
        }

        return $message;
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
            $class = $frame['class'] ?? '';
            // An anonymous class's name goes on past a null byte.
            $class = strstr($class, "\0", true) ?: $class;
            $type = $frame['type'] ?? '';
            $lines[] = "#{$index} {$where}: {$class}{$type}{$frame['function']}()";
        }
        $lines[] = '#'.count($lines).' {main}';

        return implode("\n", $lines);
    }
}
