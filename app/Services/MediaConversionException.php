<?php

namespace App\Services;

use RuntimeException;

/**
 * A queued conversion failed. The message is the same for every file and
 * cause, so the worker's report is one error mail, however many odd files
 * there are (register row D140). The previous exception has the cause, and
 * OptimizeMedia logs which file it was. The context goes to the log with the
 * report, never into the mail, so the file is named also at LOG_LEVEL=error.
 */
class MediaConversionException extends RuntimeException
{
    public function __construct(\Throwable $previous, private readonly int $mediaId, private readonly string $path)
    {
        parent::__construct('A photo or video could not be converted; the server log says which file and why.', previous: $previous);
    }

    /**
     * @return array{media_id: int, path: string}
     */
    public function context(): array
    {
        return ['media_id' => $this->mediaId, 'path' => $this->path];
    }
}
