<?php

namespace App\Services;

use RuntimeException;

/** A role change or deactivation that would leave no active admin. */
class LastAdminException extends RuntimeException {}
