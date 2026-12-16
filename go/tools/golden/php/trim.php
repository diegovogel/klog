<?php

// trim.json: Laravel's Str::trim and the two global input middleware
// (TrimStrings, ConvertEmptyStringsToNull), for go/internal/validate's Trim
// and Clean.
//
// "str_trim" runs Str::trim over every character its pattern strips and a
// few it keeps, each alone, before, after, around and inside a word, plus
// strings that are not valid UTF-8 (where Str::trim falls back to trim()).
// "middleware" sends each input through the two middleware, as a form body
// (the request bag) or as a JSON body ("json": true), and records what the
// request holds after them. Input values are pairs as in input_shape.json.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Foundation\Http\Middleware\ConvertEmptyStringsToNull;
use Illuminate\Foundation\Http\Middleware\TrimStrings;
use Illuminate\Http\Request;
use Illuminate\Support\Str;

/**
 * An array as [key, value] pairs: a string is golden_str, an int
 * {"number": text}, a float {"number": text, "float": true}. The same
 * encoder is in input_shape.php and validation.php.
 */
function trim_pairs(array $a): array
{
    $out = [];
    foreach ($a as $k => $v) {
        $out[] = [golden_str((string) $k), match (true) {
            is_array($v) => trim_pairs($v),
            is_string($v) => golden_str($v),
            is_int($v) => ['number' => (string) $v],
            is_float($v) => ['number' => (string) $v, 'float' => true],
            default => $v,
        }];
    }

    return $out;
}

return golden_script(function (): array {
    $chars = [];
    // Everything below U+0100, the Unicode white space, Laravel's invisible
    // characters, and neighbours of each that are not stripped.
    foreach (range(0, 0xFF) as $cp) {
        $chars[] = $cp;
    }
    foreach ([0x1680, 0x180B, 0x180E, 0x180F, 0x1FFF, 0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006,
        0x2007, 0x2008, 0x2009, 0x200A, 0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x2010, 0x2027, 0x2028,
        0x2029, 0x202A, 0x202F, 0x205F, 0x2060, 0x2061, 0x2062, 0x2063, 0x2064, 0x2065, 0x2066, 0x206A,
        0x206B, 0x206C, 0x206D, 0x206E, 0x206F, 0x2070, 0x034F, 0x0350, 0x061C, 0x061D, 0x115F, 0x1160,
        0x1161, 0x17B4, 0x17B5, 0x17B6, 0x2800, 0x2801, 0x3000, 0x3001, 0x3164, 0x3165, 0xFEFF, 0xFEFE,
        0xFFA0, 0xFFA1, 0x1D159, 0x1D15A, 0x1D173, 0x1D174, 0x1D175, 0x1D176, 0x1D177, 0x1D178, 0x1D179,
        0x1D17A, 0x1D17B, 0xE0020, 0xE0021, 0xE0001] as $cp) {
        $chars[] = $cp;
    }

    $inputs = ['', 'word', 'two words', "\u{00A0}\u{3000}", " \t\n\r\v\0 "];
    foreach ($chars as $cp) {
        $c = mb_chr($cp, 'UTF-8');
        array_push($inputs, $c, $c.'x', 'x'.$c, $c.'x'.$c, 'x'.$c.'y', $c.$c.'x y'.$c.$c);
    }
    array_push($inputs, "\xff", " \xff ", "\xe2\x80", " a\x80 ", "\t\xc3\x28\n", "\x00\xff\x00", "\u{00A0}\xff\u{00A0}");

    $strTrim = [];
    foreach ($inputs as $in) {
        $strTrim[] = ['in' => golden_str($in), 'out' => golden_str(Str::trim($in))];
    }

    $forms = [
        ['name' => '  Ada  ', 'email' => " ada@example.com\u{200B}", 'password' => '  secret  ',
            'password_confirmation' => ' secret ', 'current_password' => ' old ', 'Password' => ' x '],
        ['title' => '', 'content' => '   ', 'q' => "\u{3000}", 'zero' => '0', 'space_zero' => ' 0 '],
        ['user' => ['name' => ' n ', 'password' => ' p ', 'empty' => ''], 'list' => [' a ', '', '  ', 'b']],
        ['clippings' => ['', ' https://example.com ', "\t"], 'tags' => ['1', ' 2 ']],
        ['nested' => ['password' => ['current_password' => ' deep ']], 'password' => ['  a  ', '']],
        ['_method' => ' patch ', '_token' => ' t '],
        ['bad' => " \xff ", 'mixed' => "\u{00A0}\xc3\x28\u{00A0}"],
    ];
    $jsons = [
        '{"name":"  Ada  ","n":5,"f":1.5,"t":true,"z":null,"e":"","a":[" x ",""," ",3]}',
        '{"password":"  p  ","user":{"password":" q ","email":" e "},"mime_type":" image/png "}',
    ];

    $middleware = [];
    $run = function (Request $request): Request {
        $request = app(TrimStrings::class)->handle($request, fn (Request $r) => $r);

        return app(ConvertEmptyStringsToNull::class)->handle($request, fn (Request $r) => $r);
    };
    foreach ($forms as $form) {
        $request = $run(Request::create('http://localhost/form', 'POST', $form));
        $middleware[] = ['in' => trim_pairs($form), 'out' => trim_pairs($request->request->all())];
    }
    foreach ($jsons as $body) {
        $request = $run(Request::create('http://localhost/json', 'POST', [], [], [], ['CONTENT_TYPE' => 'application/json'], $body));
        $middleware[] = ['json' => true, 'in' => trim_pairs(json_decode($body, true)), 'out' => trim_pairs($request->json()->all())];
    }

    return ['str_trim' => $strTrim, 'middleware' => $middleware];
});
