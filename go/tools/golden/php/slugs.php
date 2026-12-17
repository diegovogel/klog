<?php

// slugs.json: Str::slug of tag names (Tag::findOrCreateByName keys a tag by
// it), for go/internal/memories' Slug. Each case keeps Str::ascii($name,
// 'en') too, the first step of Str::slug, so a difference shows which step
// moved.
//
// voku/portable-ascii takes a different path for a string of at most 64
// bytes than for a longer one (to_ascii's "fast path"), and keys of several
// characters (Greek digraphs, a Latin letter with a combining mark, Burmese
// and Bengali clusters) only apply where their characters are adjacent: the
// cases put each on both sides of the 64-byte line. A string that is not
// valid UTF-8 skips the map on both paths: voku strips every non-ASCII byte,
// valid characters included. "!!!" slugs to "" (D27).

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Support\Str;

return golden_script(function (): array {
    // A name of exactly $bytes bytes: $tail after ASCII padding.
    $padded = fn (string $tail, int $bytes): string => str_repeat('a', $bytes - strlen($tail)).$tail;

    $cases = [
        ['ascii word', 'Coffee'],
        ['ascii words', 'Summer Trip 2026'],
        ['already a slug', 'summer-trip'],
        ['upper case', 'BIRTHDAY PARTY'],
        ['accents', 'Café Crème brûlée'],
        ['spanish', 'Niño piñata añejo'],
        ['german', 'Straße Müller Öl Äpfel Übung'],
        ['capital sharp s', 'STRAẞE'],
        ['scandinavian', 'Ærø Øresund Åland'],
        ['ligatures', 'ﬁsh ﬂour œuvre Æsop'],
        ['polish', 'Łódź Gdańsk'],
        ['turkish', 'İstanbul ışık'],
        ['greek', 'Αθήνα ευχαριστώ'],
        ['greek digraphs', 'ΑΥ ΕΥ ου αυ'],
        ['cyrillic', 'Привет Москва'],
        ['cjk', '東京 北京'],
        ['hangul', '한국어'],
        ['arabic', 'مرحبا'],
        ['burmese cluster', 'နုပ် ကောင်'],
        ['bengali cluster', 'ভ্ল ব্ধ'],
        ['combining mark after a latin letter', "C\u{0327}a\u{0327}"],
        ['combining acute', "e\u{0301}te\u{0301}"],
        ['emoji', 'Party 🎉 time'],
        ['emoji only', '🎉🎂'],
        ['at sign', 'me@home'],
        ['at sign alone', '@'],
        ['at signs', '@@ a@b@c'],
        ['underscore', 'snake_case_name'],
        ['underscores and dashes', 'a__b--c_-_d'],
        ['mixed dashes', "a \u{2013} b \u{2014} c \u{2010} d"],
        ['leading and trailing dashes', '--a-b--'],
        ['spaces', '  a   b  '],
        ['tab newline cr', "a\tb\nc\rd"],
        ['no-break space', "a\u{00A0}b"],
        ['ideographic space', "a\u{3000}b"],
        ['zero width space', "a\u{200B}b"],
        ['punctuation', 'Hello, World! (2026)'],
        ['apostrophes', "Mom's day ’n’ more"],
        ['dots', 'v1.2.3'],
        ['symbols', '50% off & £5 €3 $2 ©'],
        ['empty after removal', '!!!'],
        ['punctuation only', '?.,;:'],
        ['empty', ''],
        ['zero', '0'],
        ['digits', '007'],
        ['control characters', "a\x01b\x10c\x13d\x7Fe"],
        ['control with non-ascii', "é\x01\x10\x13"],
        ['invalid utf-8', "caf\xC3 \xFF ok"],
        ['invalid utf-8 alone', "\xFF\xFE"],
        // Invalid UTF-8 makes voku skip the replacement map and strip every
        // non-ASCII byte, valid characters included.
        ['invalid utf-8 with accent', "Caf\u{00E9} \xFF"],
        ['invalid utf-8 with greek digraph', "\u{0391}\u{03A5}\xFF"],
        ['64 bytes ascii', $padded('Z', 64)],
        ['65 bytes ascii', $padded('Z', 65)],
        ['64 bytes with accent', $padded('é', 64)],
        ['65 bytes with accent', $padded('é', 65)],
        ['64 bytes with greek digraph', $padded('ΑΥ', 64)],
        ['65 bytes with greek digraph', $padded('ΑΥ', 65)],
        ['64 bytes with combining mark', $padded("C\u{0327}", 64)],
        ['65 bytes with combining mark', $padded("C\u{0327}", 65)],
        ['64 bytes with burmese cluster', $padded('နုပ်', 64)],
        ['65 bytes with burmese cluster', $padded('နုပ်', 65)],
        ['greek digraph letters apart', 'Α x Υ'],
        ['greek digraph letters apart long', $padded('Α x Υ', 70)],
        ['64 bytes with emoji', $padded('🎉', 64)],
        ['65 bytes with emoji', $padded('🎉', 65)],
        ['64 bytes with control', $padded("é\x01", 64)],
        ['65 bytes with control', $padded("é\x01", 65)],
        ['64 bytes with invalid utf-8', $padded("\xFF", 64)],
        ['65 bytes with invalid utf-8', $padded("\xFF", 65)],
        ['65 bytes invalid utf-8 with accent', $padded("\u{00E9}\xFF", 65)],
        ['long german', str_repeat('Größe ', 20)],
        ['long mixed', str_repeat('Ærø ΑΥ 東京 ', 8)],
    ];

    $out = [];
    foreach ($cases as [$name, $value]) {
        $out[] = [
            'name' => $name,
            'in' => golden_str($value),
            'ascii' => golden_str(Str::ascii($value, 'en')),
            'slug' => golden_str(Str::slug($value)),
        ];
    }

    return ['cases' => $out];
});
