<?php

namespace App\Services;

use RuntimeException;

/**
 * A URL that PublicHttpClient will not request: not http(s), or its host
 * resolves to a private, loopback, link-local or reserved address.
 */
class NonPublicUrlException extends RuntimeException {}
