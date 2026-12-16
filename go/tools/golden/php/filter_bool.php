<?php

// filter_bool.json: filter_var($value, FILTER_VALIDATE_BOOLEAN), which is
// Laravel's $request->boolean(), for go/internal/validate's FilterBool.
// LoginRequest reads the remember flag with it.
//
// "values" are form-like values (strings and arrays) as [key, value] pairs
// under the key "v", the encoding of trim.json. "json" are JSON literals,
// decoded with json_decode($literal, true). "requests" send a form or JSON
// body through the two global input middleware and record
// $request->boolean('remember').

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Foundation\Http\Middleware\ConvertEmptyStringsToNull;
use Illuminate\Foundation\Http\Middleware\TrimStrings;
use Illuminate\Http\Request;

/**
 * An array as [key, value] pairs, as trim.php encodes it.
 */
function filter_bool_pairs(array $a): array
{
    $out = [];
    foreach ($a as $k => $v) {
        $out[] = [golden_str((string) $k), match (true) {
            is_array($v) => filter_bool_pairs($v),
            is_string($v) => golden_str($v),
            is_int($v) => ['number' => (string) $v],
            is_float($v) => ['number' => (string) $v, 'float' => true],
            default => $v,
        }];
    }

    return $out;
}

return golden_script(function (): array {
    $words = ['1', 'true', 'on', 'yes', '0', 'false', 'off', 'no', ''];
    $strings = ['TRUE', 'On', 'YeS', 'oN', ' yes ', "\tyes\n", "\vtrue\r", '  ', '2', '-1', '01', '1.0', '+1',
        'y', 't', 'truee', 'ye s', "ye\u{017F}", "\u{0130}n", "\u{FF59}es", "yes\u{00A0}", 'ON ', ' 1 ', 'NO'];
    foreach ($words as $w) {
        $strings[] = $w;
        $strings[] = strtoupper($w);
    }
    // Every byte before and after a true word: which ones filter_var trims.
    foreach (range(0, 0xFF) as $b) {
        $strings[] = chr($b).'yes';
        $strings[] = 'on'.chr($b);
    }

    $values = [];
    foreach ($strings as $s) {
        $values[] = ['in' => filter_bool_pairs(['v' => $s]), 'out' => filter_var($s, FILTER_VALIDATE_BOOLEAN)];
    }
    foreach ([['1'], [], ['a' => 'yes'], ['on', 'off']] as $a) {
        $values[] = ['in' => filter_bool_pairs(['v' => $a]), 'out' => filter_var($a, FILTER_VALIDATE_BOOLEAN)];
    }

    $json = [];
    foreach (['true', 'false', 'null', '1', '0', '2', '-1', '-0', '1.0', '0.0', '-0.0', '1e0', '10e-1', '1.5',
        '0.1e1', '1E+0', '1e400', '"1"', '"yes"', '" on "', '"off"', '""', '[1]', '[]', '{"a":1}'] as $literal) {
        $json[] = ['in' => $literal, 'out' => filter_var(json_decode($literal, true), FILTER_VALIDATE_BOOLEAN)];
    }

    $run = function (Request $request): Request {
        $request = app(TrimStrings::class)->handle($request, fn (Request $r) => $r);

        return app(ConvertEmptyStringsToNull::class)->handle($request, fn (Request $r) => $r);
    };
    $requests = [];
    foreach ([[], ['remember' => 'on'], ['remember' => ' yes '], ['remember' => "\u{00A0}on\u{00A0}"],
        ['remember' => 'false'], ['remember' => '2'], ['remember' => ''], ['remember' => ['1']]] as $form) {
        $request = $run(Request::create('http://localhost/login', 'POST', $form));
        $requests[] = ['in' => filter_bool_pairs($form), 'out' => $request->boolean('remember')];
    }
    foreach (['{"remember":true}', '{"remember":1}', '{"remember":1.0}', '{"remember":" On "}', '{"remember":2}',
        '{"remember":null}', '{"remember":[true]}'] as $body) {
        $request = $run(Request::create('http://localhost/login', 'POST', [], [], [], ['CONTENT_TYPE' => 'application/json'], $body));
        $requests[] = ['json' => true, 'in' => filter_bool_pairs(json_decode($body, true)), 'out' => $request->boolean('remember')];
    }

    return ['values' => $values, 'json' => $json, 'requests' => $requests];
});
