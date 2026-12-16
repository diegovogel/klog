<?php

use App\Models\User;
use Illuminate\Auth\EloquentUserProvider;
use Illuminate\Auth\Events\Attempting;
use Illuminate\Auth\Events\Failed;
use Illuminate\Auth\Events\Login;
use Illuminate\Hashing\HashManager;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Hash;
use Illuminate\Testing\TestResponse;

/**
 * Records the order of auth events and password hash comparisons. The Attempting,
 * Failed and Login events all fire inside SessionGuard's timebox, so a comparison
 * logged between them ran inside it too.
 */
/**
 * The hashes the recording hasher compared against, in order.
 */
function loginTimingComparedHashes(bool $reset = false): ArrayObject
{
    static $hashes;

    if ($reset || $hashes === null) {
        $hashes = new ArrayObject;
    }

    return $hashes;
}

function loginTimingRecordSteps(): ArrayObject
{
    $steps = new ArrayObject;
    loginTimingComparedHashes(reset: true);

    $hasher = new class(app(), $steps) extends HashManager
    {
        public function __construct($container, private ArrayObject $steps)
        {
            parent::__construct($container);
        }

        public function check(#[SensitiveParameter] $value, $hashedValue, array $options = [])
        {
            $this->steps[] = 'check';
            loginTimingComparedHashes()->append($hashedValue);

            return parent::check($value, $hashedValue, $options);
        }
    };

    Hash::swap($hasher);
    Auth::forgetGuards();

    Event::listen(Attempting::class, fn () => $steps[] = 'attempting');
    Event::listen(Failed::class, fn () => $steps[] = 'failed');
    Event::listen(Login::class, fn () => $steps[] = 'login');

    return $steps;
}

function loginTimingPost(string $email, string $password): TestResponse
{
    return test()->post('/login', ['email' => $email, 'password' => $password]);
}

describe('login timing', function () {
    it('compares one password hash inside the timebox for an unknown email', function () {
        $steps = loginTimingRecordSteps();

        loginTimingPost('nobody@example.com', 'secret123')
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        expect($steps->getArrayCopy())->toBe(['attempting', 'check', 'failed']);
        // The dummy hash must cost what a real one does under the configured rounds.
        expect(loginTimingComparedHashes())->toHaveCount(1)
            ->and(Hash::needsRehash(loginTimingComparedHashes()[0]))->toBeFalse();
        $this->assertGuest();
    });

    it('compares one password hash inside the timebox for a deactivated user with the right password', function () {
        $user = User::factory()->deactivated()->create(['password' => 'secret123']);
        $steps = loginTimingRecordSteps();

        loginTimingPost($user->email, 'secret123')
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        expect($steps->getArrayCopy())->toBe(['attempting', 'check', 'failed']);
        $this->assertGuest();
    });

    it('compares one password hash inside the timebox for a deactivated user with a wrong password', function () {
        $user = User::factory()->deactivated()->create(['password' => 'secret123']);
        $steps = loginTimingRecordSteps();

        loginTimingPost($user->email, 'wrong-password')
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        expect($steps->getArrayCopy())->toBe(['attempting', 'check', 'failed']);
        $this->assertGuest();
    });

    it('compares one password hash inside the timebox for a wrong password', function () {
        $user = User::factory()->create(['password' => 'secret123']);
        $steps = loginTimingRecordSteps();

        loginTimingPost($user->email, 'wrong-password')
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        expect($steps->getArrayCopy())->toBe(['attempting', 'check', 'failed']);
        $this->assertGuest();
    });

    it('logs in an active user with the right password after one comparison', function () {
        $user = User::factory()->create(['password' => 'secret123']);
        $steps = loginTimingRecordSteps();

        loginTimingPost($user->email, 'secret123')->assertRedirect('/');

        expect($steps->getArrayCopy())->toBe(['attempting', 'check', 'login']);
        $this->assertAuthenticatedAs($user);
    });

    it('still rehashes an outdated password hash on login', function () {
        $user = User::factory()->create();
        User::query()->whereKey($user->id)->update(['password' => password_hash('secret123', PASSWORD_BCRYPT, ['cost' => 5])]);

        loginTimingPost($user->email, 'secret123')->assertRedirect('/');

        $stored = $user->fresh()->password;
        expect(password_get_info($stored)['options']['cost'])->toBe((int) config('hashing.bcrypt.rounds'))
            ->and(Hash::check('secret123', $stored))->toBeTrue();
    });

    it('puts the guard user provider back after the attempt', function () {
        $user = User::factory()->create(['password' => 'secret123']);

        loginTimingPost($user->email, 'wrong-password');

        expect(Auth::guard()->getProvider())->toBeInstanceOf(EloquentUserProvider::class);
    });

    it('throttles unknown emails like known ones', function () {
        for ($i = 0; $i < 5; $i++) {
            loginTimingPost('nobody@example.com', 'secret123')
                ->assertSessionHasErrors(['email' => __('auth.failed')]);
        }

        loginTimingPost('nobody@example.com', 'secret123')->assertSessionHasErrors('email');

        expect(session('errors')->get('email')[0])->toContain('Too many login attempts');
    });
});
