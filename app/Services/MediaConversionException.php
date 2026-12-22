<?php

namespace App\Services;

use RuntimeException;

/**
 * A queued conversion failed. The message is the same for every file and
 * cause, so the worker's report is one error mail, however many odd files
 * there are (register row D140). The previous exception has the cause, and
 * OptimizeMedia logs which file it was.
 */
class MediaConversionException extends RuntimeException
{
    public function __construct(\Throwable $previous)
    {
        parent::__construct('A photo or video could not be converted; the server log says which file and why.', previous: $previous);
    }
}
