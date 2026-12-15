<?php

// Makes Laravel's Encrypter draw its IVs from a fixed sequence, so
// laravel_crypt.json is the same on every run. Encrypter calls random_bytes()
// unqualified inside its namespace, and PHP looks for a function of that
// namespace before the global one. Nothing else about the payloads changes:
// they are still written by Laravel's own encrypt().

declare(strict_types=1);

namespace Illuminate\Encryption;

function random_bytes(int $length): string
{
    $n = seeded_iv_calls(1);
    $out = '';
    for ($i = 0; strlen($out) < $length; $i++) {
        $out .= hash('sha256', "laravel_crypt.json iv {$n} {$i}", true);
    }

    return substr($out, 0, $length);
}

/**
 * How many IVs were drawn here, after adding $add. The script checks it, so a
 * call that PHP resolved to the global function before this file was loaded
 * cannot slip a random IV into the golden.
 */
function seeded_iv_calls(int $add = 0): int
{
    static $calls = 0;
    $calls += $add;

    return $calls;
}
