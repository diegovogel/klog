<?php

// entities.json: the PHP string functions the sanitize ports copy, beside
// strip_tags (strip_tags.json):
//
//   - html_entity_decode($s, ENT_QUOTES | ENT_HTML5, 'UTF-8'): which numeric
//     references decode, which HTML5 names decode and to what, and targeted
//     and seeded strings for the parser around them;
//   - htmlspecialchars($s, ENT_QUOTES, 'UTF-8') as HtmlSanitizer calls it, and
//     Laravel's e() (EncodedHtmlString::convert, which adds ENT_SUBSTITUTE);
//   - trim() with its default list;
//   - mb_strtolower() as SearchService::buildMatchQuery calls it (valid UTF-8
//     only): the per-code-point map, the two sets PHP's final-sigma rule reads,
//     and seeded strings around U+03A3.
//
// `go generate ./internal/sanitize` turns "named" and "lower" into
// go/internal/sanitize/tables.go.

declare(strict_types=1);

require_once __DIR__.'/lib.php';


return golden_script(function (): array {
    $decode = fn (string $s): string => html_entity_decode($s, ENT_QUOTES | ENT_HTML5, 'UTF-8');

    // Every numeric reference, decimal and hex. PHP either decodes one to its
    // code point or leaves it as written.
    $numeric = ['dec' => [], 'hex' => []];
    for ($n = 0; $n <= 0x110010; $n++) {
        $char = ($n <= 0x10FFFF && ($n < 0xD800 || $n > 0xDFFF)) ? mb_chr($n, 'UTF-8') : null;
        foreach (['dec' => "&#{$n};", 'hex' => '&#x'.dechex($n).';'] as $kind => $ref) {
            $got = $decode($ref);
            if ($got === $char) {
                $numeric[$kind][] = $n;
            } elseif ($got !== $ref) {
                throw new RuntimeException("{$ref} decoded to neither itself nor its code point");
            }
        }
    }

    // Every HTML5 name. PHP needs the semicolon; the Go port relies on that.
    $names = array_values(array_filter(
        file(__DIR__.'/html5_entity_names.txt', FILE_IGNORE_NEW_LINES),
        fn (string $line) => $line !== '' && $line[0] !== '#',
    ));
    $named = [];
    $notDecoded = [];
    foreach ($names as $name) {
        if ($decode("&{$name} x") !== "&{$name} x") {
            throw new RuntimeException("&{$name} decodes without its semicolon");
        }
        $got = $decode("&{$name};");
        if ($got === "&{$name};") {
            $notDecoded[] = $name;
        } else {
            $named[] = [$name, $got];
        }
    }

    $targeted = [
        '&#x0x41;', '&#X0X41;', '&#x0X41;', '&#x0x;', '&#x0xg;', '&#0x41;', '&#x00x41;', '&#xx41;',
        '&#x041;', '&#x0041;', '&#x0x9;',
        '&#65', '&#65;', '&#065;', '&#0000000000065;', '&#99999999999999999999;', '&#x00000000000041;',
        '&#1114111;', '&#1114112;', '&#x10FFFF;', '&#x110000;', '&#xFFFFFFFFFFFFFFFFFFFF;',
        '&#xD800;', '&#55296;', '&#xDFFF;', '&#xFFFE;', '&#xFFFF;', '&#x1FFFE;', '&#xFDD0;', '&#xFDEF;', '&#xFDF0;',
        '&#13;', '&#x0D;', '&#11;', '&#9;', '&#10;', '&#12;', '&#31;', '&#32;', '&#126;', '&#127;', '&#128;', '&#159;', '&#160;', '&#0;',
        '&#x;', '&#;', '&;', '&a;', '&amp', '&amp;', '&AMP;', '&Amp;', '&lt', 'x&lt;', '&lt;', 'ab&lt', '&lt;&gt;', '&&lt;',
        '&#&#60;', '&amp;lt;', '&nbsp;', '&NotNestedLessLess;', '&nGt;', '&nLt;', '&nGtv;', '&apos;', '&quot;', '&QUOT;',
        '&#39;', '&#x27;', '&notin;', '&notit;', '&not', '&not;', '&noti;', 'a&b', '&', '&#', '&#x', '&x;', '&ab', '&abc',
        '&ThisIsNotAnEntityNameButItIsVeryLongIndeed;', '&ampx;', '&amp;amp;', "&\xff;", "&lt\xff;", "&#x41\x00;", "&lt;\x00",
        'a&#97;b', '&#x61;&#X62;&#99;', '&lt;&lt;&lt', '&#60', '&#x3c', 'x&#60;', 'xy&#60;', '&#60;x',
        "&\u{00e9};", '&eacute;&Eacute;&EACUTE;', '&sup2;&sup;&supe;', '&frac12;&frac1;', '&AElig;&AEli;', '&Tab;&NewLine;&nbsp;&ensp;',
    ];
    $corpus = array_values(array_map(
        fn (array $c) => $c[1],
        array_filter(require __DIR__.'/html_corpus.php', fn (array $c) => $c[0] === 'entities' || $c[0] === 'unicode'),
    ));
    mt_srand(20261216);
    $alphabet = ['&', '&', '&', '#', '#', 'x', 'X', '0', '1', '6', '9', 'a', 'f', 'F', 'g', ';', ';', ';', 'lt', 'amp', 'AMP', 'nbsp',
        'x3c', '0x', ' ', 'notin', 'not', '1114111', '55296', 'FFFE', 'D800', 'DFFF', '10FFFF', "\xff", "\u{00e9}", 'sup', 'frac12'];
    $seeded = golden_seeded($alphabet, 3000, 10);
    $decodeCases = array_map(fn (string $s) => [golden_str($s), golden_str($decode($s))], array_merge($targeted, $corpus, $seeded));

    // htmlspecialchars and e(): every string of up to two bytes from an
    // alphabet of the bytes that matter to PHP's UTF-8 decoder, then seeded
    // byte strings.
    $bytes = ['A', '&', '"', "'", '<', '>', "\x00", "\x7f", "\x80", "\x8f", "\x90", "\x9f", "\xa0", "\xbf", "\xc0", "\xc1", "\xc2",
        "\xdf", "\xe0", "\xed", "\xee", "\xef", "\xf0", "\xf4", "\xf5", "\xff"];
    $special = [''];
    foreach ($bytes as $a) {
        $special[] = $a;
        foreach ($bytes as $b) {
            $special[] = $a.$b;
        }
    }
    mt_srand(20261217);
    $special = array_merge($special, golden_seeded($bytes, 4000, 7), [
        "\xe2\x82\xac", "\xf0\x9f\x98\x80", "\xed\x9f\xbf", "\xed\xa0\x80", "\xef\xbf\xbf", "\xf4\x8f\xbf\xbf", "\xf4\x90\x80\x80",
        "\xe0\xa0\x80", "\xe0\x9f\xbf", "\xf0\x90\x80\x80", "\xf0\x8f\xbf\xbf", "Tom & \"Jerry\" <'x'>", "&amp;&lt;", "caf\u{e9}",
        "\xf1\x80\x80\x80", "\xf3\xbf\xbf\xbf",
    ]);
    $specialCases = array_map(fn (string $s) => [
        golden_str($s),
        golden_str(htmlspecialchars($s, ENT_QUOTES, 'UTF-8')),
        golden_str(Illuminate\Support\EncodedHtmlString::convert($s)),
    ], $special);

    $trimCases = [];
    $chars = [' ', "\t", "\n", "\r", "\x0b", "\x0c", "\x00", 'a', "\xa0"];
    $strings = [''];
    for ($len = 1; $len <= 3; $len++) {
        $next = [];
        foreach ($strings as $s) {
            if (strlen($s) === $len - 1) {
                foreach ($chars as $c) {
                    $next[] = $s.$c;
                }
            }
        }
        $strings = array_merge($strings, $next);
    }
    foreach ($strings as $s) {
        $trimCases[] = [golden_str($s), golden_str(trim($s))];
    }

    return [
        'numeric' => ['dec' => golden_ranges($numeric['dec']), 'hex' => golden_ranges($numeric['hex'])],
        'named' => $named,
        'named_not_decoded' => $notDecoded,
        'decode_cases' => $decodeCases,
        'specialchars_cases' => $specialCases,
        'trim_cases' => $trimCases,
        'lower' => golden_lower(),
    ];
}, ['laravel/framework']);

/**
 * mb_strtolower(), probed one code point at a time. For U+03A3 PHP looks at
 * the nearest character before and after that is not case-ignorable: final
 * sigma when the one before is cased and the one after is not. A character
 * that is both cased and case-ignorable is skipped, unlike Unicode's own
 * Final_Sigma rule (mb_strtolower("ʰΣ") is "ʰσ"). Three probes per code
 * point give the two sets; the script refuses to write if they disagree.
 *
 * @return array<string, mixed>
 */
function golden_lower(): array
{
    $sigma = "\u{03A3}";
    $final = "\u{03C2}";
    $map = [];
    $cased = [];
    $ignorable = [];
    for ($cp = 0; $cp <= 0x10FFFF; $cp++) {
        if ($cp >= 0xD800 && $cp <= 0xDFFF) {
            continue;
        }
        $c = mb_chr($cp, 'UTF-8');
        $lower = mb_strtolower($c);
        if ($lower !== $c) {
            $map[] = [$cp, $lower];
        }
        $before = str_ends_with(mb_strtolower($c.$sigma), $final);
        $afterCased = str_ends_with(mb_strtolower('A'.$c.$sigma), $final);
        $nextCased = substr(mb_strtolower('A'.$sigma.$c), 1, 2) !== $final;
        if ($nextCased !== $before) {
            throw new RuntimeException(sprintf('U+%04X: the final-sigma probes disagree', $cp));
        }
        if ($before) {
            $cased[] = $cp;
        } elseif ($afterCased) {
            $ignorable[] = $cp;
        }
    }

    $fixed = ["\u{0391}\u{03A3} \u{03A3}\u{0391} \u{02B0}\u{03A3} A\u{02B0}\u{03A3}", "\u{03A3}\u{0391}\u{03A3}", "\u{03A3}", "\u{03A3}\u{03A3}",
        "\u{0391}\u{03A3}1", "\u{0391}\u{03A3}_", "\u{0391}\u{03A3}'\u{0391}", "\u{0130}", "\u{0130}\u{03A3}", "\u{0391}\u{03A3}\u{0301}",
        "\u{0391}\u{0301}\u{03A3}", 'HELLO WORLD', "\u{1E9E}\u{01C5}\u{2160}\u{00AA}\u{1F88}", "\u{FF21}\u{10400}\u{1E900}"];
    mt_srand(20261218);
    $alphabet = ["\u{03A3}", "\u{03A3}", "\u{03A3}", "\u{03C3}", "\u{03C2}", 'A', 'a', "\u{03A9}", "\u{03C9}", '1', '_', ' ', "'", '.', ':',
        "\u{0301}", "\u{00AD}", "\u{02B0}", "\u{0345}", "\u{0130}", "\u{1E9E}", "\u{01C5}", "\u{2160}", "\u{00AA}", "\u{00B7}", "\u{2019}",
        "\u{65E5}", "\u{00A0}", "\u{1F88}", "\u{0587}"];
    $cases = array_map(fn (string $s) => [$s, mb_strtolower($s)], array_merge($fixed, golden_seeded($alphabet, 3000, 8)));

    return [
        'map' => $map,
        'cased' => golden_ranges($cased),
        'ignorable' => golden_ranges($ignorable),
        'cases' => $cases,
    ];
}

/**
 * Distinct strings of 1 to $maxLen tokens, from mt_rand as seeded by the caller.
 *
 * @param  list<string>  $alphabet
 * @return list<string>
 */
function golden_seeded(array $alphabet, int $count, int $maxLen): array
{
    $n = count($alphabet);
    $seen = [];
    $out = [];
    while (count($out) < $count) {
        $len = mt_rand(1, $maxLen);
        $s = '';
        for ($j = 0; $j < $len; $j++) {
            $s .= $alphabet[mt_rand(0, $n - 1)];
        }
        if (! isset($seen[$s])) {
            $seen[$s] = true;
            $out[] = $s;
        }
    }

    return $out;
}
