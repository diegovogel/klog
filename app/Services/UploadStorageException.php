<?php

namespace App\Services;

use RuntimeException;

/**
 * A file of an upload could not be stored. The message names no session, chunk
 * or file, so one cause is one error mail; context() gives the log those.
 */
class UploadStorageException extends RuntimeException
{
    /**
     * @param  array<string, mixed>  $context
     * @param  bool  $retryable  false when the file itself is the cause, so storing it again fails the same way
     */
    public function __construct(string $message, private array $context = [], ?\Throwable $previous = null, public readonly bool $retryable = true)
    {
        parent::__construct($message, previous: $previous);
    }

    /**
     * A warning or filesystem error, with the names taken out of its text.
     *
     * @param  array<string, mixed>  $context
     */
    public static function from(\Throwable $e, array $context, bool $retryable = true): self
    {
        $message = preg_replace(
            ['/[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}/i', '/\b\d+\.part\b/', '/\b\d+ bytes\b/'],
            ['*', '*.part', '* bytes'],
            $e->getMessage(),
        );

        return new self('Could not store the upload: '.$message, $context + ['error' => $e->getMessage()], $e, $retryable);
    }

    /**
     * @return array<string, mixed>
     */
    public function context(): array
    {
        return $this->context;
    }
}
