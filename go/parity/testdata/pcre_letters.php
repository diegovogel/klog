<?php

// Prints which code points this PHP's PCRE takes for a letter or a number,
// and for a space, under /u, as [first, last] ranges: the two lists of
// search_match.json (tools/golden/php/search_match.php), for
// TestSearch_PCRELettersAsGolden. It needs no Laravel.

declare(strict_types=1);

$ranges = function (string $pattern): array {
    $out = [];
    for ($cp = 0; $cp <= 0x10FFFF; $cp++) {
        if ($cp >= 0xD800 && $cp <= 0xDFFF) {
            continue;
        }
        $r = preg_match($pattern, mb_chr($cp, 'UTF-8'));
        if ($r === false) {
            fwrite(STDERR, 'preg_match failed on U+'.dechex($cp).PHP_EOL);
            exit(1);
        }
        if ($r !== 1) {
            continue;
        }
        $last = count($out) - 1;
        if ($last >= 0 && $out[$last][1] === $cp - 1) {
            $out[$last][1] = $cp;
        } else {
            $out[] = [$cp, $cp];
        }
    }

    return $out;
};

echo json_encode([
    'pcre' => PCRE_VERSION,
    'letter_or_number' => $ranges('/[\p{L}\p{N}]/u'),
    'space' => $ranges('/\s/u'),
]);
