<?php

namespace App\Auth;

use Illuminate\Auth\EloquentUserProvider;
use Illuminate\Contracts\Auth\Authenticatable;

/**
 * The users provider: Eloquent's, except that a login for an unknown email still
 * costs one password hash comparison. SessionGuard only compares when a user was
 * found, so without this a missing account answers faster than a wrong password.
 */
class TimingSafeUserProvider extends EloquentUserProvider
{
    /**
     * A bcrypt hash (cost 12, the production default) of a random value nobody knows.
     */
    private const DUMMY_HASH = '$2y$12$VgFDhC3F6UNR3oaBrUaSzuGWYMny/nWn7mOSkNf8l7qEWDi3d1VyS';

    public function retrieveByCredentials(#[\SensitiveParameter] array $credentials): ?Authenticatable
    {
        $user = parent::retrieveByCredentials($credentials);

        if ($user === null && is_string($credentials['password'] ?? null)) {
            $this->spendOneHash($credentials['password']);
        }

        return $user;
    }

    /**
     * Costs what one real comparison does. When the hashing config matches the
     * constant (bcrypt at cost 12), that is a comparison against it. Otherwise
     * hashing a fixed value once at the configured cost takes the same time, with
     * nothing to keep between requests (an FPM worker keeps no state). The value is
     * fixed, not the submitted password: make() enforces BCRYPT_LIMIT and check()
     * does not, so hashing an over-long password would fail only for unknown emails.
     */
    private function spendOneHash(string $password): void
    {
        if ($this->hasher->needsRehash(self::DUMMY_HASH)) {
            $this->hasher->make('timing-safe-dummy-password');

            return;
        }

        $this->hasher->check($password, self::DUMMY_HASH);
    }
}
