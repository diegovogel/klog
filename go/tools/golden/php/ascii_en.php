<?php

// ascii_en.json: the replacement map voku/portable-ascii applies for
// Str::ascii($s, 'en') (to_ascii with replace_single_chars_only false), for
// go/internal/memories (ascii_en.go, by `go generate`), whose Slug ports
// Str::slug.
//
// "map" is to_ascii_replace's table for that call: the all-languages map
// merged with the language map ("en" has none, which "language_entries"
// pins), as [key, replacement] pairs in PHP's array order. Keys of several
// characters are included: strtr() gives the longest key at a position
// precedence, and the short-string path only feeds it the keys whose
// characters occur in the input. "regex_ascii" and "regex_printable_ascii"
// are voku's two patterns, which decide its shortcuts (the first has \x10
// and \x13 where \x0A and \x0D were meant).

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use voku\helper\ASCII;

return golden_script(function (): array {
    $class = new ReflectionClass(ASCII::class);
    $all = $class->getMethod('getAsciiAllReplacementMap')->invoke(null, false, false);
    $language = $class->getMethod('getAsciiLanguageReplacementMap')->invoke(null, 'en', false, false);
    $merged = array_merge([], $all, $language);

    $map = [];
    foreach ($merged as $key => $replacement) {
        if (! is_string($key) || ! is_string($replacement)) {
            throw new RuntimeException('a key or replacement is not a string: '.var_export([$key, $replacement], true));
        }
        $map[] = [golden_str($key), golden_str($replacement)];
    }

    // The map is what to_ascii hands strtr(): check it on a string that
    // takes the long path (over 64 bytes) and holds a key of several
    // characters, so a voku change that builds the map elsewhere fails here.
    $probe = str_repeat('x', 64)."\u{0391}\u{03A5}";
    if (Illuminate\Support\Str::ascii($probe, 'en') !== strtr($probe, $merged)) {
        throw new RuntimeException('Str::ascii does not apply the merged map with strtr');
    }

    return [
        'language_entries' => count($language),
        'regex_ascii' => golden_str($class->getStaticPropertyValue('REGEX_ASCII')),
        'regex_printable_ascii' => golden_str($class->getConstant('REGEX_PRINTABLE_ASCII')),
        'map' => $map,
    ];
});
