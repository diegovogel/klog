<?php

// search_match.json: SearchService::buildMatchQuery, for
// go/internal/memories' MatchQuery.
//
// "letter_or_number" and "space" are the code points PCRE's [\p{L}\p{N}] and
// \s match under /u, asked one at a time over every code point, as [first,
// last] ranges: PHP's PCRE decides them, not Go's Unicode version.
// match_tables.go is generated from the first. "cases" are the inputs of the
// PHP tests, hand-picked edges and seeded random strings over an alphabet of
// punctuation, spaces, marks, sigma and letters newer than PCRE's Unicode.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\SearchService;

return golden_script(function (): array {
    $search = new SearchService;

    $points = function (string $pattern): array {
        $out = [];
        for ($cp = 0; $cp <= 0x10FFFF; $cp++) {
            if ($cp >= 0xD800 && $cp <= 0xDFFF) {
                continue;
            }
            $r = preg_match($pattern, mb_chr($cp, 'UTF-8'));
            if ($r === false) {
                throw new RuntimeException("preg_match failed on U+".dechex($cp));
            }
            if ($r === 1) {
                $out[] = $cp;
            }
        }

        return golden_ranges($out);
    };

    $inputs = [
        // The PHP tests'.
        'operators' => '"birthday" (party):', 'prefix' => 'birth part', 'blank' => '   ', 'unicode' => 'café 2026',
        'reserved' => 'AND OR NOT hello', 'injection' => '"; DROP TABLE memories; --', 'bare reserved' => 'AND OR NOT',
        // Edges.
        'empty' => '', 'nbsp' => "a\u{00A0}b", 'only nbsp' => "\u{00A0}", 'vertical tab' => "a\x0Bb", 'nul' => "x\0y",
        'form feed' => "a\x0Cb", 'cr lf tab' => "a\r\n\tb", 'dotted I' => 'İSTANBUL', 'final sigma' => 'ΟΔΟΣ ΣΟΦΙΑ',
        'sigmas' => 'ΑΒΣ.Σ Σ', 'combining mark' => "e\u{0301}cole", 'underscores' => 'snake_case __',
        'all operators' => 'AND OR NOT NEAR(a b)', 'soft hyphen' => "a\u{00AD}b", 'zero width' => "a\u{200B}b",
        'numbers' => 'ǅ Ⅻ ²', 'apostrophes' => "O'Brien don’t", 'only punctuation' => '!!!', 'plus' => '+++',
        'zero' => '0', 'mongolian separator' => "a\u{180E}b", 'ideographic space' => "a\u{3000}b",
        'next line' => "a\u{0085}b", 'line separator' => "a\u{2028}b", 'emoji' => 'cake 🎂 party',
        'cjk' => '誕生日 パーティー', 'new in 16' => "\u{1C89}a \u{105C0} \u{2EBF0}", 'mixed' => 'a*b:c^d(e)f"g-h+i',
        'long' => str_repeat('a ', 100), 'long token' => str_repeat('b', 200),
        // Not UTF-8: the /u pattern fails and nothing is searched for.
        'bad utf8' => "caf\xC3", 'bad byte' => "a \xFF b", 'surrogate' => "\xED\xA0\x80", 'overlong' => "\xC0\xAF",
    ];

    $alphabet = ['a', 'B', 'c', 'Z', '0', '9', '_', '_', '"', "'", '(', ')', '*', ':', '+', '-', '^', '.', ',', ';', '!', '?',
        '{', '}', '/', '\\', '&', '<', '>', '%', '=', '|', '~', ' ', ' ', ' ', "\t", "\n", "\x0B", "\x0C", "\r", "\0",
        "\u{00A0}", "\u{0085}", "\u{1680}", "\u{180E}", "\u{2000}", "\u{200B}", "\u{2028}", "\u{3000}", "\u{FEFF}",
        "\u{0301}", "\u{0308}", "\u{00AD}", "\u{200D}", "\u{FE0F}", 'Σ', 'σ', 'ς', 'Α', 'İ', 'ı', 'ǅ', 'Ⅻ', '²', '½', '٣', 'é', 'É',
        'ß', 'ẞ', 'ʰ', "\u{2019}", "\u{1C89}", "\u{105C0}", "\u{2EBF0}", "\u{10D50}", "\u{A7CB}", '中', '한', '🎂', 'ﬁ', 'Å',
        'AND', 'OR', 'NOT', 'NEAR'];
    $random = new Random\Randomizer(new Random\Engine\Mt19937(20261221));
    for ($i = 0; $i < 600; $i++) {
        $s = '';
        $n = $random->getInt(1, 24);
        for ($j = 0; $j < $n; $j++) {
            $s .= $alphabet[$random->getInt(0, count($alphabet) - 1)];
        }
        $inputs["random {$i}"] = $s;
    }

    $cases = [];
    foreach ($inputs as $id => $in) {
        $cases[] = ['id' => (string) $id, 'in' => golden_str($in), 'out' => golden_str($search->buildMatchQuery($in))];
    }

    return [
        'letter_or_number' => $points('/[\p{L}\p{N}]/u'),
        'space' => $points('/\s/u'),
        'cases' => $cases,
    ];
});
