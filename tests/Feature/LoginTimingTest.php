<?php

use App\Models\User;
use Illuminate\Auth\Events\Attempting;
use Illuminate\Auth\Events\Failed;
use Illuminate\Auth\Events\Login;
use Illuminate\Hashing\HashManager;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Event;
use Illuminate\Support\Facades\Hash;

/**
 * Records the order of auth events and expensive hash operations: a comparison
 * ('check', with the hash it used) or a new hash ('make'). The Attempting, Failed
 * and Login events all fire inside SessionGuard's timebox, so an operation
 * logged between them ran inside it too.
 *
 * @return object{steps: ArrayObject, hashes: ArrayObject}
 */
function loginTimingRecorder(): object
{
    $recorder = (object) ['steps' => new ArrayObject, 'hashes' => new ArrayObject];

    Hash::swap(new class(app(), $recorder) extends HashManager
    {
        public function __construct($container, private object $recorder)
        {
            parent::__construct($container);
        }

        public function check(#[SensitiveParameter] $value, $hashedValue, array $options = [])
        {
            $this->recorder->steps[] = 'check';
            $this->recorder->hashes[] = $hashedValue;

            return parent::check($value, $hashedValue, $options);
        }

        public function make(#[SensitiveParameter] $value, array $options = [])
        {
            $this->recorder->steps[] = 'make';

            return parent::make($value, $options);
        }
    });
    Auth::forgetGuards();

    Event::listen(Attempting::class, fn () => $recorder->steps[] = 'attempting');
    Event::listen(Failed::class, fn () => $recorder->steps[] = 'failed');
    Event::listen(Login::class, fn () => $recorder->steps[] = 'login');

    return $recorder;
}

describe('login timing', function () {
    it('compares one password hash inside the timebox for every known email', function (Closure $credentials) {
        [$email, $password] = $credentials();
        $recorder = loginTimingRecorder();

        $this->post('/login', ['email' => $email, 'password' => $password])
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        expect($recorder->steps->getArrayCopy())->toBe(['attempting', 'check', 'failed']);
        $this->assertGuest();
    })->with([
        'a deactivated user with the right password' => [fn () => [User::factory()->deactivated()->create(['password' => 'secret123'])->email, 'secret123']],
        'a deactivated user with a wrong password' => [fn () => [User::factory()->deactivated()->create(['password' => 'secret123'])->email, 'wrong-password']],
        'a wrong password' => [fn () => [User::factory()->create(['password' => 'secret123'])->email, 'wrong-password']],
    ]);

    it('compares against the dummy hash for an unknown email when it matches the hashing config', function () {
        config(['hashing.bcrypt.rounds' => 12]);
        $recorder = loginTimingRecorder();

        $this->post('/login', ['email' => 'nobody@example.com', 'password' => 'secret123'])
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        expect($recorder->steps->getArrayCopy())->toBe(['attempting', 'check', 'failed'])
            ->and(Hash::needsRehash($recorder->hashes[0]))->toBeFalse();
    });

    it('hashes once at the configured cost for an unknown email when the dummy hash does not match it', function () {
        expect(Hash::needsRehash(password_hash('x', PASSWORD_BCRYPT, ['cost' => 12])))->toBeTrue();
        $recorder = loginTimingRecorder();

        $this->post('/login', ['email' => 'nobody@example.com', 'password' => 'secret123'])
            ->assertSessionHasErrors(['email' => __('auth.failed')]);

        // One operation, as for a known email: never a new hash plus a comparison.
        expect($recorder->steps->getArrayCopy())->toBe(['attempting', 'make', 'failed']);
    });

    it('answers an over-long password for an unknown email like one for a known email under BCRYPT_LIMIT', function () {
        config(['hashing.bcrypt.limit' => 72]);
        $user = User::factory()->create(['password' => 'secret123']);
        $tooLong = str_repeat('a', 100);

        $this->post('/login', ['email' => 'nobody@example.com', 'password' => $tooLong])
            ->assertSessionHasErrors(['email' => __('auth.failed')]);
        $this->post('/login', ['email' => $user->email, 'password' => $tooLong])
            ->assertSessionHasErrors(['email' => __('auth.failed')]);
        $this->assertGuest();
    });

    it('logs in an active user with the right password after one comparison', function () {
        $user = User::factory()->create(['password' => 'secret123']);
        $recorder = loginTimingRecorder();

        $this->post('/login', ['email' => $user->email, 'password' => 'secret123'])->assertRedirect('/');

        expect($recorder->steps->getArrayCopy())->toBe(['attempting', 'check', 'login']);
        $this->assertAuthenticatedAs($user);
    });

    it('still rehashes an outdated password hash on login', function () {
        $user = User::factory()->create();
        User::query()->whereKey($user->id)->update(['password' => password_hash('secret123', PASSWORD_BCRYPT, ['cost' => 5])]);

        $this->post('/login', ['email' => $user->email, 'password' => 'secret123'])->assertRedirect('/');

        $stored = $user->fresh()->password;
        expect(password_get_info($stored)['options']['cost'])->toBe((int) config('hashing.bcrypt.rounds'))
            ->and(Hash::check('secret123', $stored))->toBeTrue();
    });

    it('throttles unknown emails like known ones', function () {
        for ($i = 0; $i < 5; $i++) {
            $this->post('/login', ['email' => 'nobody@example.com', 'password' => 'secret123'])
                ->assertSessionHasErrors(['email' => __('auth.failed')]);
        }

        $this->post('/login', ['email' => 'nobody@example.com', 'password' => 'secret123'])
            ->assertSessionHasErrors('email');

        expect(session('errors')->get('email')[0])->toContain('Too many login attempts');
    });
});
