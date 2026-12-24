<?php

// cookies.json, for go/internal/netguard: what Guzzle's CookieJar sends to
// "to" after reading each of "responses" from "from". The cases sit on the
// edges of the jar's limits and of its reading. No request is sent.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use GuzzleHttp\Cookie\CookieJar;
use GuzzleHttp\Psr7\Request;
use GuzzleHttp\Psr7\Response;

return golden_script(function (): array {
    $zone = date_default_timezone_get();
    date_default_timezone_set('UTC');

    $cases = [];
    // Each of $responses is the Set-Cookie fields of one response.
    $add = function (string $name, array $responses, string $from = 'http://example.com/', ?string $to = null) use (&$cases): void {
        $to ??= $from;
        $jar = new CookieJar;
        foreach ($responses as $headers) {
            $jar->extractCookies(new Request('GET', $from), new Response(200, ['Set-Cookie' => $headers]));
        }
        $cases[] = [
            'name' => $name,
            'from' => $from,
            'to' => $to,
            'responses' => array_map(fn (array $h): array => array_map(golden_str(...), $h), $responses),
            'sent' => golden_str($jar->withCookieHeader(new Request('GET', $to))->getHeaderLine('Cookie')),
        ];
    };

    // The length of one Set-Cookie field.
    foreach ([8189, 8190, 8191] as $length) {
        $add("a field of $length bytes", [['a=1; x='.str_repeat('x', $length - strlen('a=1; x='))]]);
    }
    // "Cookie: ", the pairs and "; " between them.
    foreach ([8190, 8191] as $length) {
        $value = str_repeat('x', intdiv($length - strlen('Cookie: a=; b='), 2));
        $second = str_repeat('y', $length - strlen('Cookie: a=; b=') - strlen($value));
        $add("a header of $length bytes", [["a=$value"], ["b=$second"]]);
    }
    // One cookie that fills the header has no "; " to count.
    $add('one cookie filling the header', [['a='.str_repeat('x', 8190 - strlen('Cookie: a='))]]);
    // At most 50 are taken from one response and 150 sent.
    $many = fn (int $from, int $count): array => array_map(fn (int $i): string => "c$i=1", range($from, $from + $count - 1));
    $add('51 in one response', [$many(0, 51)]);
    $add('151 in four', [$many(0, 50), $many(50, 50), $many(100, 50), $many(150, 1)]);
    // What is not taken does not count towards the 50.
    foreach (['no name' => '=x', 'a bad name' => 'a(=x', 'expired' => 'z=1; Max-Age=0', 'the same again' => 'a=1'] as $name => $field) {
        $add("50 with $name, then one more", [[...($name === 'the same again' ? ['a=1'] : []), ...array_fill(0, 50, $field), 'b=2']]);
    }

    // Names.
    // Psr7 refuses a control character in a field before the jar sees it.
    foreach (["a!b", "a~", "a b", "a@", "a}", "a\x80"] as $bad) {
        $add('a name '.bin2hex($bad), [["$bad=1", 'z=2']]);
    }

    // Flags: what is true, and that a change of one replaces the cookie,
    // which moves it to the end.
    foreach (['Secure', 'secure=1', 'secure=0', 'secure=', 'Secure=false'] as $flag) {
        $add("a cookie with $flag over http", [["a=1; $flag"]]);
    }
    foreach (['Discard', 'HttpOnly', 'discard=0', 'httponly=1', 'Max-Age', 'Max-Age=x', 'Max-Age=1.2.3', 'other=1', '0', ''] as $attribute) {
        $add("the same cookie again with \"$attribute\"", [['a=1', 'b=2', "a=1; $attribute"]]);
    }

    // Max-Age.
    foreach (['1', '0', '-1', 'x', '1.2.3', '1e3', '99999999999999999999', '-99999999999999999999'] as $age) {
        $add("Max-Age=$age", [["a=1; Max-Age=$age"]]);
        $add("Max-Age=$age with a later Expires", [["a=1; Expires=4102444800; Max-Age=$age"]]);
        $add("Max-Age=$age with Expires=0", [["a=1; Expires=0; Max-Age=$age"]]);
    }

    // Dates. Past ones drop the cookie, future ones keep it.
    foreach (['1', '-1', '4102444800', '99999999999', '1099511627776', 'Sat, 01 Jan 2000 24:00:00 GMT',
        '1 Jan 2000 23:59:60', '31-Dec-1999', '1 Jan 2000', '1 Jan 99', '1 Jan 70', '1 Jan 69', '1 Sept 2000',
        'Wed, 01-Jan-2098 00:00:00 GMT', '01 Dec 2000 00:00:00 +0000', 'soon', '2000-01-01', '2098-01-01',
    ] as $date) {
        $add("Expires=$date", [["a=1; Expires=$date"]]);
    }
    // A date read as the timestamp it names leaves the cookie where it was.
    foreach ([
        'Thu, 01-Jan-2099 12:34:56 GMT', '1 Sept 2099', '1 September 2099', '31 December 2099 23:59',
        '1 Jan 2099 24:00', '1 Jan 2099 12:00:60', '1 Jan 2099 00:00 +0130', '1 Jan 2099 00:00 -0130',
        '1 Jan 2099 00:00:00 +01:30', '1 Jan 69', '2099-01-01 01:02:03', 'Thu Jan  1 00:00:00 2099',
    ] as $date) {
        $at = strtotime($date);
        $add("\"$date\" is $at", [["a=1; Expires=$date", 'b=2', "a=1; Expires=$at"]]);
    }

    // The default path, and which paths a cookie goes to.
    foreach (['', '/', '/a', '/a/', '/a/b', '//b', '/a/b/c'] as $path) {
        $from = "http://example.com$path";
        $add("the default path of \"$path\"", [['a=1', 'a=2; Path=/', 'a=3; Path=/a']], $from, 'http://example.com/a/b');
        $add("sent from \"$path\"", [['a=1']], $from, 'http://example.com/zz');
    }
    foreach (['/', '/a', '/a/', '/ab', 'a'] as $path) {
        foreach (['', '/a', '/a/', '/a/b', '/ab'] as $to) {
            $add("Path=$path to \"$to\"", [["a=1; Path=$path"]], 'http://example.com/', "http://example.com$to");
        }
    }

    // A Path that does not start with "/" is the default one.
    foreach (['/a', '/a/b', '//b'] as $from) {
        $add("a relative Path from \"$from\"", [['a=1; Path=x', 'a=2; Path=/']], "http://example.com$from", 'http://example.com/a/b');
    }

    // Which cookies are one cookie.
    $add('the same name on another path', [['a=1; Path=/x', 'a=2; Path=/']], 'http://example.com/x');
    $add('the same name for the domain and the host', [['a=1; Domain=example.com', 'a=2']]);
    $add('the same name for two domains', [['a=1; Domain=www.example.com', 'a=2; Domain=example.com']], 'http://www.example.com/');
    $add('an expired one takes only its own', [
        ['a=1', 'b=1', 'a=2; Path=/x', 'a=3; Domain=example.com'],
        ['a=0; Max-Age=0'],
    ], 'http://example.com/x');

    // Domains.
    foreach (['example.com', '.example.com', 'EXAMPLE.com', 'example.com.', '.', 'com', 'ample.com', 'www.example.com', 'other.com'] as $domain) {
        $add("Domain=$domain", [["a=1; Domain=$domain"]], 'http://www.example.com/', 'http://api.www.example.com/');
        $add("Domain=$domain, back to the host", [["a=1; Domain=$domain"]], 'http://www.example.com/');
    }
    foreach ([['1', 'x.1'], ['x.1', 'a.x.1'], ['1.', 'x.1'], ['127.0.0.1', 'x.127.0.0.1'], ['0x7f.1', 'a.0x7f.1'], ['a%2f', 'b.a%2f']] as [$domain, $host]) {
        $add("Domain=$domain from $host", [["a=1; Domain=$domain"]], "http://$host/");
    }
    // An address takes no domain it does not itself end in.
    $add('Domain=example.com from an address', [['a=1; Domain=example.com']], 'http://127.0.0.1/', 'http://example.com/');

    date_default_timezone_set($zone);

    return ['cases' => $cases];
});
