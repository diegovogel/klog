<?php

namespace App\Auth;

use Illuminate\Contracts\Auth\Authenticatable;
use Illuminate\Contracts\Auth\UserProvider;
use Illuminate\Contracts\Hashing\Hasher;

/**
 * Wraps a user provider so a login for an unknown email still costs one password
 * hash comparison. SessionGuard only compares when a user was found, so without
 * this a missing account answers faster than a wrong password.
 */
class TimingSafeUserProvider implements UserProvider
{
    /**
     * A bcrypt hash (cost 12, the production default) of a random value nobody knows.
     */
    private const DUMMY_HASH = '$2y$12$VgFDhC3F6UNR3oaBrUaSzuGWYMny/nWn7mOSkNf8l7qEWDi3d1VyS';

    private static ?string $configuredDummyHash = null;

    public function __construct(
        private UserProvider $inner,
        private Hasher $hasher,
    ) {}

    public function retrieveById($identifier): ?Authenticatable
    {
        return $this->inner->retrieveById($identifier);
    }

    public function retrieveByToken($identifier, #[\SensitiveParameter] $token): ?Authenticatable
    {
        return $this->inner->retrieveByToken($identifier, $token);
    }

    public function updateRememberToken(Authenticatable $user, #[\SensitiveParameter] $token): void
    {
        $this->inner->updateRememberToken($user, $token);
    }

    public function retrieveByCredentials(#[\SensitiveParameter] array $credentials): ?Authenticatable
    {
        $user = $this->inner->retrieveByCredentials($credentials);

        if ($user === null && is_string($credentials['password'] ?? null)) {
            $this->hasher->check($credentials['password'], $this->dummyHash());
        }

        return $user;
    }

    public function validateCredentials(Authenticatable $user, #[\SensitiveParameter] array $credentials): bool
    {
        return $this->inner->validateCredentials($user, $credentials);
    }

    public function rehashPasswordIfRequired(Authenticatable $user, #[\SensitiveParameter] array $credentials, bool $force = false): void
    {
        $this->inner->rehashPasswordIfRequired($user, $credentials, $force);
    }

    /**
     * The comparison must cost what a real one does, so when the hashing config
     * differs from the constant's (another cost or driver), a matching hash is
     * made and kept until the config changes again.
     */
    private function dummyHash(): string
    {
        if (! $this->hasher->needsRehash(self::DUMMY_HASH)) {
            return self::DUMMY_HASH;
        }

        if (self::$configuredDummyHash === null || $this->hasher->needsRehash(self::$configuredDummyHash)) {
            self::$configuredDummyHash = $this->hasher->make(bin2hex(random_bytes(20)));
        }

        return self::$configuredDummyHash;
    }
}
