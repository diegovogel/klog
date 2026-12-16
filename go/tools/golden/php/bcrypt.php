<?php

// bcrypt.json: PHP's bcrypt as the app uses it (Laravel's BcryptHasher over
// password_hash, password_verify and password_needs_rehash), for
// go/internal/auth's Hasher.
//
// "hashes" are bcrypt hashes of passwords around the 72-byte limit at the
// costs the app runs (4 in tests, 10 in the parity harness, 12 in
// production), each with what password_verify answers for the password, its
// first 72 and 71 bytes, and the password plus one byte. password_hash draws
// a random salt, so the recorded hash is crypt() with a fixed salt, which is
// the same algorithm: the script checks (at cost 4) that password_hash and
// Laravel's Hash::make of the same password answer every one of those verify
// questions the same way (no limit is configured, so Hash::make cuts over-long
// input at 72 bytes instead of refusing it).
//
// "verify" is a truth table of password_verify and of Laravel's Hash::check,
// which with the default hashing config (verify on) refuses any hash that
// password_get_info does not call bcrypt, $2a$ and $2b$ included, by throwing.
// "needs_rehash" is password_needs_rehash at each cost. "hashed_cast" is what
// the users model's 'hashed' cast does with a password that looks like a
// hash: keeps it, hashes it, or refuses it. "nul" is what a NUL
// byte in a password does to password_hash and to Hash::make, and
// "nul_positions" shows that a NUL anywhere in the input is refused, past
// byte 72 too: the check runs before the 72-byte cut.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Auth\TimingSafeUserProvider;
use App\Models\User;
use Illuminate\Support\Facades\Hash;

/**
 * A bcrypt salt of 22 characters, from the label, canonical in its last
 * character (base64 of 16 bytes in bcrypt's alphabet).
 */
function bcrypt_salt(string $label): string
{
    $raw = substr(hash('sha256', "bcrypt.json salt {$label}", true), 0, 16);

    return substr(strtr(base64_encode($raw),
        'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/',
        './ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789'), 0, 22);
}

function bcrypt_crypt(string $password, int $cost, string $label): string
{
    $hash = crypt($password, sprintf('$2y$%02d$%s', $cost, bcrypt_salt($label)));
    if (strlen($hash) !== 60 || ! str_starts_with($hash, sprintf('$2y$%02d$', $cost))) {
        throw new RuntimeException("crypt failed for {$label}: {$hash}");
    }

    return $hash;
}

/**
 * The value of $f, or the class and message of what it threw.
 */
function bcrypt_outcome(Closure $f): mixed
{
    try {
        return $f();
    } catch (Throwable $e) {
        return ['error' => ['class' => get_class($e), 'message' => $e->getMessage()]];
    }
}

return golden_script(function (): array {
    if (config('hashing.driver') !== 'bcrypt' || config('hashing.bcrypt.verify') !== true
        || config('hashing.bcrypt.limit') !== null || (int) config('hashing.bcrypt.rounds') !== 12) {
        throw new RuntimeException('the hashing config is not the default the app runs with');
    }

    $passwords = [
        'ascii' => 'correct horse battery staple',
        'empty' => '',
        'multibyte' => "p\u{00E4}ssw\u{00F6}rd \u{65E5}\u{672C} \u{1F642}",
        '71 bytes' => str_repeat('abcdefghi', 7).'jklmnopq',
        '72 bytes' => str_repeat('abcdefgh', 9),
        '73 bytes' => str_repeat('abcdefgh', 9).'Z',
        '100 bytes' => str_repeat('0123456789', 10),
        // A two-byte character across byte 72: the cut falls inside it.
        'multibyte across 72' => str_repeat('a', 71)."\u{00E9}tail",
        // A four-byte character ending exactly at byte 72.
        'multibyte ending at 72' => str_repeat('b', 68)."\u{1F642}",
    ];

    $hashes = [];
    foreach ([4, 10, 12] as $cost) {
        foreach ($passwords as $name => $pw) {
            $hash = bcrypt_crypt($pw, $cost, "{$name} {$cost}");
            $questions = [
                'password' => $pw,
                'first_72' => substr($pw, 0, 72),
                'first_71' => substr($pw, 0, 71),
                'plus_byte' => $pw.'x',
            ];
            $verify = [];
            foreach ($questions as $q => $candidate) {
                $verify[$q] = password_verify($candidate, $hash);
            }
            // The cut does not depend on the cost, so the random-salt
            // cross-check runs at the cheapest one.
            if ($cost === 4) {
                $real = password_hash($pw, PASSWORD_BCRYPT, ['cost' => $cost]);
                $laravel = Hash::make($pw, ['rounds' => $cost]);
                foreach ($questions as $q => $candidate) {
                    if (password_verify($candidate, $real) !== $verify[$q] || Hash::check($candidate, $laravel) !== $verify[$q]) {
                        throw new RuntimeException("password_hash and crypt disagree on {$name} {$q}");
                    }
                }
            }
            $hashes[] = ['name' => $name, 'password' => golden_str($pw), 'bytes' => strlen($pw), 'cost' => $cost,
                'hash' => $hash, 'verify' => $verify];
        }
    }

    // TimingSafeUserProvider compares an unknown email against this hash.
    $dummy = (new ReflectionClassConstant(TimingSafeUserProvider::class, 'DUMMY_HASH'))->getValue();
    $abc = bcrypt_crypt('abc', 4, 'verify abc');
    $a = bcrypt_crypt('a', 4, 'verify a');
    $empty = bcrypt_crypt('', 4, 'verify empty');
    $long = bcrypt_crypt(str_repeat('x', 72), 4, 'verify long');
    $prefixed = fn (string $p, string $h): string => $p.substr($h, 4);
    $cases = [
        ['name' => 'exact', 'password' => 'abc', 'hash' => $abc],
        ['name' => 'prefix of the password', 'password' => 'ab', 'hash' => $abc],
        ['name' => 'longer than the password', 'password' => 'abcd', 'hash' => $abc],
        ['name' => 'other case', 'password' => 'ABC', 'hash' => $abc],
        ['name' => 'NUL after the password', 'password' => "abc\0", 'hash' => $abc],
        ['name' => 'NUL then more', 'password' => "a\0b", 'hash' => $a],
        ['name' => 'NUL first', 'password' => "\0abc", 'hash' => $empty],
        ['name' => 'empty against empty', 'password' => '', 'hash' => $empty],
        ['name' => 'empty against abc', 'password' => '', 'hash' => $abc],
        ['name' => '72 bytes', 'password' => str_repeat('x', 72), 'hash' => $long],
        ['name' => '73 bytes', 'password' => str_repeat('x', 73), 'hash' => $long],
        ['name' => '200 bytes', 'password' => str_repeat('x', 200), 'hash' => $long],
        ['name' => '71 bytes', 'password' => str_repeat('x', 71), 'hash' => $long],
        ['name' => 'NUL at byte 71', 'password' => str_repeat('x', 71)."\0", 'hash' => $long],
        ['name' => 'NUL past byte 72', 'password' => str_repeat('x', 72)."\0y", 'hash' => $long],
        ['name' => '2a prefix', 'password' => 'abc', 'hash' => $prefixed('$2a$', $abc)],
        ['name' => '2b prefix', 'password' => 'abc', 'hash' => $prefixed('$2b$', $abc)],
        ['name' => '2x prefix', 'password' => 'abc', 'hash' => $prefixed('$2x$', $abc)],
        ['name' => '2a prefix, wrong password', 'password' => 'abd', 'hash' => $prefixed('$2a$', $abc)],
        ['name' => 'empty hash', 'password' => 'abc', 'hash' => ''],
        ['name' => 'not a hash', 'password' => 'abc', 'hash' => 'not a hash'],
        ['name' => 'truncated hash', 'password' => 'abc', 'hash' => substr($abc, 0, 59)],
        ['name' => 'the dummy hash', 'password' => 'timing-safe-dummy-password', 'hash' => $dummy],
    ];
    $verify = [];
    foreach ($cases as $c) {
        $verify[] = [
            'name' => $c['name'],
            'password' => golden_str($c['password']),
            'hash' => $c['hash'],
            'password_verify' => password_verify($c['password'], $c['hash']),
            'laravel_check' => bcrypt_outcome(fn () => Hash::check($c['password'], $c['hash'])),
            'info_algo_name' => password_get_info($c['hash'])['algoName'],
        ];
    }

    $rehashHashes = [
        bcrypt_crypt('rehash', 4, 'rehash 4'),
        bcrypt_crypt('rehash', 10, 'rehash 10'),
        bcrypt_crypt('rehash', 12, 'rehash 12'),
        $prefixed('$2a$', bcrypt_crypt('rehash', 12, 'rehash 12')),
        $prefixed('$2b$', bcrypt_crypt('rehash', 12, 'rehash 12')),
        $dummy,
        '',
        'not a hash',
    ];
    // Values at the edge of what password_get_info calls bcrypt (60 bytes,
    // "$2y$", two digits for a cost of 4 to 31, then "$"; the rest is not
    // checked) or argon2 (the text from the second byte to the next "$" is
    // argon2i or argon2id), for the rehash check and the hashed cast.
    $rest = substr(bcrypt_crypt('rehash', 12, 'rehash 12'), 7);
    $lookalikes = [
        '$2y$04$'.$rest,
        '$2y$13$'.$rest,
        '$2y$31$'.$rest,
        '$2y$03$'.$rest,
        '$2y$32$'.$rest,
        '$2y$00$'.$rest,
        '$2y$9$$'.$rest,
        '$2y$ 9$'.$rest,
        '$2y$+9$'.$rest,
        '$2y$1x$'.$rest,
        '$2y$12X'.$rest,
        '$2yX12$'.$rest,
        '$2y$12$'.str_repeat('!', 53),
        '$2y$12$'.$rest.'x',
        '$2a$12$'.$rest,
        '$argon2id$v=19$m=65536,t=4,p=1$c2FsdHNhbHQ$aGFzaGhhc2g',
        '$argon2i$',
        'Xargon2id$',
        '$argon2d$v=19$m=65536,t=4,p=1$c2FsdHNhbHQ$aGFzaGhhc2g',
        '$argon2id',
        '$ARGON2ID$',
        'correct horse battery staple',
    ];
    $needsRehash = [];
    foreach ([...$rehashHashes, ...$lookalikes] as $hash) {
        foreach ([4, 10, 12] as $cost) {
            $php = password_needs_rehash($hash, PASSWORD_BCRYPT, ['cost' => $cost]);
            if (Hash::needsRehash($hash, ['rounds' => $cost]) !== $php) {
                throw new RuntimeException('Hash::needsRehash disagrees with password_needs_rehash');
            }
            $needsRehash[] = ['hash' => $hash, 'cost' => $cost, 'needs_rehash' => $php];
        }
    }

    // The users model's 'hashed' cast (User::create, revokeSessions): a value
    // password_get_info gives an algorithm is kept when it is bcrypt at a cost
    // up to the configured one and refused otherwise; anything else is hashed.
    $hashedCast = [];
    foreach ($lookalikes as $value) {
        $hashedCast[] = ['value' => $value, 'outcome' => bcrypt_outcome(function () use ($value): string {
            $stored = (new User)->forceFill(['password' => $value])->getAttributes()['password'];
            if ($stored === $value) {
                return 'kept';
            }
            if (password_get_info($stored)['algoName'] !== 'bcrypt' || ! password_verify($value, $stored)) {
                throw new LogicException('the cast stored neither the value nor its hash');
            }

            return 'hashed';
        })];
    }

    return [
        'hashes' => $hashes,
        'verify' => $verify,
        'needs_rehash' => $needsRehash,
        'hashed_cast' => $hashedCast,
        'nul' => [
            'password_hash' => bcrypt_outcome(fn () => password_hash("a\0b", PASSWORD_BCRYPT, ['cost' => 4])),
            'laravel_make' => bcrypt_outcome(fn () => Hash::make("a\0b", ['rounds' => 4])),
        ],
        'nul_positions' => array_map(fn (string $pw): array => [
            'password' => golden_str($pw),
            'bytes' => strlen($pw),
            'laravel_make' => bcrypt_outcome(fn () => Hash::make($pw, ['rounds' => 4])),
        ], ["\0abc", str_repeat('x', 71)."\0", str_repeat('x', 72)."\0", str_repeat('x', 100)."\0y"]),
    ];
});
