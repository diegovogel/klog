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
            $this->hasher->check($credentials['password'], $this->dummyHash());
        }

        return $user;
    }

    /**
     * The comparison must cost what a real one does, so when the hashing config
     * differs from the constant's (another cost or driver), a matching hash is made.
     */
    private function dummyHash(): string
    {
        return $this->hasher->needsRehash(self::DUMMY_HASH)
            ? $this->hasher->make(bin2hex(random_bytes(20)))
            : self::DUMMY_HASH;
    }
}
