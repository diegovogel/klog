<?php

namespace App\Services;

use RuntimeException;

/**
 * A resend the service refuses, with a message meant for the admin. Any other
 * exception from a resend (a mail transport failure included) is reported and
 * shown as a fixed text, so its own message never reaches the page.
 */
class InviteRefusedException extends RuntimeException {}
