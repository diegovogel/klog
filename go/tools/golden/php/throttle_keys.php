<?php

// throttle_keys.json: the login throttle key, LoginRequest::throttleKey(),
// which is Str::transliterate(Str::lower($email).'|'.$ip), for
// go/internal/auth's ThrottleKey.
//
// "table" is Str::transliterate of each code point that Str::lower
// (mb_strtolower) can put in a string, probed one code point at a time: the
// image of mb_strtolower over every Unicode scalar value, ASCII included.
// Runs of consecutive code points of that set with the same output are one
// [first, last, output] row; a code point missing from the rows is one
// mb_strtolower never produces. voku/portable-ascii maps each character on
// its own, except that a string it finds pure ASCII (its pattern lets
// U+0010 and U+0013 through, by a decimal-for-hex slip) is returned as is,
// while a string with any other character has every control character but
// tab, LF and CR removed: "strings" covers that, and every case runs through
// the real LoginRequest (without the input middleware, so no trimming).

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Http\Requests\Auth\LoginRequest;
use Illuminate\Support\Str;

return golden_script(function (): array {
    $image = [];
    for ($cp = 0; $cp <= 0x10FFFF; $cp++) {
        if ($cp >= 0xD800 && $cp <= 0xDFFF) {
            continue;
        }
        foreach (mb_str_split(mb_strtolower(mb_chr($cp, 'UTF-8'), 'UTF-8'), 1, 'UTF-8') as $c) {
            $image[mb_ord($c, 'UTF-8')] = true;
        }
    }
    // U+03A3 lowers to U+03C2 (final sigma) only after a cased letter.
    $image[0x03C2] = true;
    ksort($image);

    // One call per code point would be quadratic: voku keeps every mapping
    // it made in a map it passes to strtr() on each later call. So ASCII is
    // probed one character at a time (a lone ASCII character takes the
    // pure-ASCII shortcut), and the rest in batches of characters each
    // followed by LF, which voku keeps and maps on its own, split again on
    // LF. A sample probed alone checks that batching changes nothing.
    $points = array_keys($image);
    $out = [];
    $sample = [];
    foreach ($points as $i => $cp) {
        if ($cp < 0x80) {
            $out[$cp] = Str::transliterate(chr($cp));
        } elseif ($cp < 0x800 || $i % 101 === 0) {
            $sample[$cp] = Str::transliterate(mb_chr($cp, 'UTF-8'));
        }
    }
    $rest = array_values(array_filter($points, fn (int $cp): bool => $cp >= 0x80));
    foreach (array_chunk($rest, 4096) as $chunk) {
        $batch = '';
        foreach ($chunk as $cp) {
            $batch .= mb_chr($cp, 'UTF-8')."\n";
        }
        $pieces = explode("\n", Str::transliterate($batch));
        if (count($pieces) !== count($chunk) + 1 || end($pieces) !== '') {
            throw new RuntimeException(sprintf('a batch from U+%04X did not split back into its characters', $chunk[0]));
        }
        foreach ($chunk as $j => $cp) {
            $out[$cp] = $pieces[$j];
        }
    }
    foreach ($sample as $cp => $alone) {
        if ($out[$cp] !== $alone) {
            throw new RuntimeException(sprintf('U+%04X: %s alone, %s in a batch', $cp, var_export($alone, true), var_export($out[$cp], true)));
        }
    }

    $table = [];
    $last = null;
    foreach ($points as $cp) {
        if (preg_match('/^[\x00-\x7F]*$/', $out[$cp]) !== 1) {
            throw new RuntimeException(sprintf('U+%04X transliterates to non-ASCII', $cp));
        }
        if ($last !== null && $table[$last][1] === $cp - 1 && $table[$last][2] === $out[$cp]) {
            $table[$last][1] = $cp;

            continue;
        }
        $table[] = [$cp, $cp, golden_str($out[$cp])];
        $last = array_key_last($table);
    }

    $key = function (string $email, string $ip): string {
        $request = LoginRequest::create('http://localhost/login', 'POST', ['email' => $email], [], [], ['REMOTE_ADDR' => $ip]);

        return $request->throttleKey();
    };

    $cases = [
        ['ascii', 'user@example.com', '127.0.0.1'],
        ['mixed case', 'User.Name@Example.COM', '127.0.0.1'],
        ['unicode local', "\u{00FC}\u{00F1}\u{00EE}@example.com", '203.0.113.9'],
        ['unicode local upper', "\u{00DC}\u{00D1}\u{00CE}@EXAMPLE.com", '203.0.113.9'],
        ['unicode domain', "a@m\u{00FC}nchen.de", '127.0.0.1'],
        ['ipv6', 'user@example.com', '2001:db8::1'],
        ['ipv6 mapped', 'user@example.com', '::ffff:192.0.2.1'],
        ['dotted capital I', "\u{0130}stanbul@example.com", '127.0.0.1'],
        ['sigma final', "\u{039F}\u{03A3}@example.com", '127.0.0.1'],
        ['sigma medial', "\u{03A3}\u{039F}@example.com", '127.0.0.1'],
        ['german sharp s', "Stra\u{00DF}e@example.com", '127.0.0.1'],
        ['capital sharp s', "STRA\u{1E9E}E@example.com", '127.0.0.1'],
        ['cjk', "\u{7528}\u{6237}@example.com", '127.0.0.1'],
        ['hangul', "\u{D55C}\u{AE00}@example.com", '127.0.0.1'],
        ['cyrillic', "\u{041F}\u{0440}\u{0438}\u{0432}\u{0435}\u{0442}@example.com", '127.0.0.1'],
        ['emoji', "\u{1F642}@example.com", '127.0.0.1'],
        ['unknown symbol', "\u{2603}@example.com", '127.0.0.1'],
        ['zero width space', "a\u{200B}b@example.com", '127.0.0.1'],
        ['zero width joiner', "a\u{200D}b@example.com", '127.0.0.1'],
        ['soft hyphen', "a\u{00AD}b@example.com", '127.0.0.1'],
        ['bom', "\u{FEFF}a@example.com", '127.0.0.1'],
        ['no-break space', "a\u{00A0}b@example.com", '127.0.0.1'],
        ['ideographic space', "a\u{3000}b@example.com", '127.0.0.1'],
        ['bidi override', "a\u{202E}b@example.com", '127.0.0.1'],
        ['combining mark', "e\u{0301}@example.com", '127.0.0.1'],
        ['smart quotes', "\u{201C}a\u{201D}@example.com", '127.0.0.1'],
        ['ellipsis', "a\u{2026}@example.com", '127.0.0.1'],
        ['fullwidth', "\u{FF21}\u{FF42}@example.com", '127.0.0.1'],
        ['ligature', "\u{FB01}@example.com", '127.0.0.1'],
        ['DLE alone', "a\x10b@example.com", '127.0.0.1'],
        ['DLE with non-ASCII', "\u{00E9}\x10b@example.com", '127.0.0.1'],
        ['DC3 alone', "a\x13b@example.com", '127.0.0.1'],
        ['DC3 with non-ASCII', "\u{00E9}\x13b@example.com", '127.0.0.1'],
        ['SOH alone', "a\x01b@example.com", '127.0.0.1'],
        ['tab and newline with non-ASCII', "\u{00E9}\ta\nb\rc@example.com", '127.0.0.1'],
        ['DEL with non-ASCII', "\u{00E9}\x7F@example.com", '127.0.0.1'],
        ['NUL', "a\0b@example.com", '127.0.0.1'],
        ['empty', '', '127.0.0.1'],
        ['long ascii', str_repeat('a', 70).'@example.com', '127.0.0.1'],
        ['long with non-ASCII', str_repeat('a', 70)."\u{00E9}@example.com", '127.0.0.1'],
    ];
    $strings = [];
    foreach ($cases as [$name, $email, $ip]) {
        $strings[] = ['name' => $name, 'email' => golden_str($email), 'ip' => $ip, 'key' => golden_str($key($email, $ip))];
    }

    return ['table' => $table, 'strings' => $strings];
});
