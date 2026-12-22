<?php

namespace App\Services;

use RuntimeException;

/**
 * A response body longer than the caller of PublicHttpClient accepts.
 */
class ResponseTooLargeException extends RuntimeException {}
