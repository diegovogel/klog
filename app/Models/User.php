<?php

namespace App\Models;

// use Illuminate\Contracts\Auth\MustVerifyEmail;
use App\Enums\TwoFactorMethod;
use App\Enums\UserRole;
use Database\Factories\UserFactory;
use Illuminate\Database\Eloquent\Builder;
use Illuminate\Database\Eloquent\Factories\HasFactory;
use Illuminate\Database\Eloquent\Relations\HasMany;
use Illuminate\Database\Eloquent\Relations\HasOne;
use Illuminate\Foundation\Auth\User as Authenticatable;
use Illuminate\Notifications\Notifiable;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Str;

class User extends Authenticatable
{
    /** @use HasFactory<UserFactory> */
    use HasFactory, Notifiable;

    /**
     * @var list<string>
     */
    protected $fillable = [
        'name',
        'email',
        'password',
        'role',
        'deactivated_at',
        'session_invalidated_at',
        'two_factor_method',
        'two_factor_secret',
        'two_factor_recovery_codes',
        'two_factor_confirmed_at',
    ];

    /**
     * @var list<string>
     */
    protected $hidden = [
        'password',
        'remember_token',
        'two_factor_secret',
        'two_factor_recovery_codes',
    ];

    protected function casts(): array
    {
        return [
            'email_verified_at' => 'datetime',
            'password' => 'hashed',
            'role' => UserRole::class,
            'deactivated_at' => 'datetime',
            'session_invalidated_at' => 'datetime',
            'session_epoch' => 'integer',
            'two_factor_method' => TwoFactorMethod::class,
            'two_factor_secret' => 'encrypted',
            'two_factor_recovery_codes' => 'encrypted:array',
            'two_factor_confirmed_at' => 'datetime',
        ];
    }

    /**
     * Whether a user (other than $ignoreId) has this address, ASCII letters
     * compared without case: two accounts must not share a mailbox.
     */
    public static function emailTaken(string $email, ?int $ignoreId = null): bool
    {
        return static::query()
            ->whereRaw('email = ? COLLATE NOCASE', [$email])
            ->when($ignoreId !== null, fn (Builder $query) => $query->whereKeyNot($ignoreId))
            ->exists();
    }

    public function rememberedDevices(): HasMany
    {
        return $this->hasMany(TwoFactorRememberedDevice::class);
    }

    public function memories(): HasMany
    {
        return $this->hasMany(Memory::class);
    }

    public function invite(): HasOne
    {
        return $this->hasOne(UserInvite::class);
    }

    public function isAdmin(): bool
    {
        return $this->role === UserRole::ADMIN;
    }

    public function isActive(): bool
    {
        return $this->deactivated_at === null;
    }

    public function isDeactivated(): bool
    {
        return ! $this->isActive();
    }

    public function deactivate(): void
    {
        DB::transaction(function () {
            $this->revokeSessions(['deactivated_at' => now()]);
            $this->invalidateSessions();
        });
    }

    /**
     * Sets a new password and revokes every other session, remember cookie and
     * remembered 2FA device. Returns the new session epoch, for the acting
     * session (if any) to keep.
     */
    public function changePassword(string $password): int
    {
        return DB::transaction(function () use ($password): int {
            // A password set by hand ends a pending invite. Left in place, its
            // link could set another one, and the purge would delete the user.
            $this->invite()->whereNull('accepted_at')->delete();

            return $this->revokeSessions(['password' => $password]);
        });
    }

    /**
     * The one writer of a revocation: increments session_epoch in the same
     * UPDATE that writes session_invalidated_at (read by the pre-epoch fallback
     * in EnsureUserActive) and $attributes, and returns the new epoch, read back
     * in the same transaction. A session that should survive stores it as
     * auth.epoch. With $everyDevice the remember token is cycled and every
     * remembered 2FA device forgotten; log out other devices keeps both for the
     * acting device and passes false.
     *
     * @param  array<string, mixed>  $attributes
     */
    public function revokeSessions(array $attributes = [], bool $everyDevice = true): int
    {
        return DB::transaction(function () use ($attributes, $everyDevice): int {
            if ($everyDevice) {
                $attributes['remember_token'] = Str::random(60);
            }

            // Filled through the model so casts apply (a password is hashed),
            // then written with the increment in one UPDATE.
            $this->forceFill($attributes + ['session_invalidated_at' => now()]);
            $this->updateTimestamps();

            static::query()
                ->whereKey($this->getKey())
                ->update($this->getDirty() + ['session_epoch' => DB::raw('session_epoch + 1')]);

            $this->forceFill(['session_epoch' => static::query()->whereKey($this->getKey())->value('session_epoch')])
                ->syncOriginal();

            if ($everyDevice) {
                $this->rememberedDevices()->delete();
            }

            return $this->session_epoch;
        });
    }

    private function invalidateSessions(): void
    {
        if (config('session.driver') !== 'database') {
            return;
        }

        DB::table(config('session.table', 'sessions'))
            ->where('user_id', $this->id)
            ->delete();
    }

    public function reactivate(): void
    {
        $this->update(['deactivated_at' => null]);
    }

    public function hasTwoFactorEnabled(): bool
    {
        return $this->two_factor_method !== null
            && $this->two_factor_confirmed_at !== null;
    }

    public function usesTwoFactorMethod(TwoFactorMethod $method): bool
    {
        return $this->two_factor_method === $method;
    }

    public function unusedRecoveryCodeCount(): int
    {
        return count($this->two_factor_recovery_codes ?? []);
    }

    public function scopeActive(Builder $query): Builder
    {
        return $query->whereNull('deactivated_at');
    }

    public function scopeDeactivated(Builder $query): Builder
    {
        return $query->whereNotNull('deactivated_at');
    }

    /**
     * Whether the install has more than one user. Cached for the request
     * (array driver is reset between tests via Laravel's app reset).
     */
    public static function multipleExist(): bool
    {
        return Cache::driver('array')->remember(
            'users.multiple_exist',
            60,
            fn () => static::query()->count() > 1,
        );
    }
}
