<?php

// input_shape.json: what Laravel's $request->all() holds, after the global
// input middleware, for raw query strings and bodies, for
// go/internal/validate's parsers (ParseQuery, ParseForm, ParseJSON, Builder)
// and Clean.
//
// PHP fills $_GET, $_POST and $_FILES itself, so the query, form and
// multipart cases go to a `php -S` child (max_input_vars 1000,
// max_input_nesting_level 64) whose router, written into the scratch
// folder, runs Symfony's Request::createFromGlobals() and sends back the
// parsed bags and error_get_last(). This script then builds Laravel's
// request from them as Request::capture() does (createFromBase), runs
// TrimStrings and ConvertEmptyStringsToNull, and records all(). JSON cases
// need no child: Laravel decodes the body itself.
//
// "too_many" is whether PHP warned "Input variables exceeded". Values in
// "all" are pairs: [key, value] with a string as golden_str, an int as
// {"number": text}, a float as {"number": text, "float": true}, a file as
// {"file": {client_name, client_type, size, error}}. "all_depth" is how
// deeply all() nests; "all" is null when that is over 100.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Foundation\Http\Middleware\ConvertEmptyStringsToNull;
use Illuminate\Foundation\Http\Middleware\TrimStrings;
use Illuminate\Http\Request;
use Illuminate\Http\UploadedFile;
use Symfony\Component\HttpFoundation\Request as SymfonyRequest;

/**
 * An array as pairs (see the header). The same encoder is in trim.php and
 * validation.php.
 */
function shape_pairs(array $a): array
{
    $out = [];
    foreach ($a as $k => $v) {
        $out[] = [golden_str((string) $k), match (true) {
            is_array($v) => shape_pairs($v),
            is_string($v) => golden_str($v),
            is_int($v) => ['number' => (string) $v],
            is_float($v) => ['number' => (string) $v, 'float' => true],
            $v instanceof UploadedFile => ['file' => [
                'client_name' => golden_str($v->getClientOriginalName()),
                'client_type' => golden_str($v->getClientMimeType()),
                'size' => $v->getError() === UPLOAD_ERR_OK ? $v->getSize() : 0,
                'error' => $v->getError(),
            ]],
            default => $v,
        }];
    }

    return $out;
}

const SHAPE_ROUTER = <<<'PHP'
<?php
require getenv('KLOG_SHAPE_AUTOLOAD');
$r = Symfony\Component\HttpFoundation\Request::createFromGlobals();
$files = function ($v) use (&$files) {
    if (is_array($v)) {
        return array_map($files, $v);
    }
    if ($v instanceof Symfony\Component\HttpFoundation\File\UploadedFile) {
        return ['__file' => [$v->getClientOriginalName(), $v->getClientMimeType(),
            $v->getError() === UPLOAD_ERR_OK ? $v->getSize() : 0, $v->getError()]];
    }
    return $v;
};
$error = error_get_last();
echo base64_encode(serialize([
    'query' => $r->query->all(),
    'request' => $r->request->all(),
    'files' => $files($r->files->all()),
    'too_many' => $error !== null && str_contains($error['message'], 'Input variables exceeded'),
]));
PHP;

return golden_script(function (): array {
    $tmp = sys_get_temp_dir();
    $router = $tmp.'/input_shape_router.php';
    file_put_contents($router, SHAPE_ROUTER);

    $probe = stream_socket_server('tcp://127.0.0.1:0');
    $port = (int) substr(strrchr(stream_socket_get_name($probe, false), ':'), 1);
    fclose($probe);
    $env = getenv();
    $env['KLOG_SHAPE_AUTOLOAD'] = base_path('vendor/autoload.php');
    $server = proc_open([PHP_BINARY, '-d', 'max_input_vars=1000', '-d', 'max_input_nesting_level=64',
        '-d', 'display_errors=0', '-d', 'log_errors=0', '-d', 'upload_tmp_dir='.$tmp,
        '-d', 'upload_max_filesize=2M', '-d', 'post_max_size=8M', '-d', 'max_file_uploads=100',
        '-S', '127.0.0.1:'.$port, $router], [0 => ['pipe', 'r'], 1 => ['file', '/dev/null', 'w'], 2 => ['file', '/dev/null', 'w']], $pipes, $tmp, $env);
    try {
        // golden_script turns every warning into an exception, so the
        // refused connections while the server starts are silenced here.
        $deadline = microtime(true) + 10;
        set_error_handler(fn (): bool => true);
        try {
            while (($s = fsockopen('127.0.0.1', $port)) === false) {
                if (microtime(true) > $deadline) {
                    throw new RuntimeException('php -S did not start');
                }
                usleep(50000);
            }
        } finally {
            restore_error_handler();
        }
        fclose($s);

        $send = function (string $method, string $query, string $contentType, string $body) use ($port): array {
            $s = fsockopen('127.0.0.1', $port);
            $head = "{$method} /".($query === '' ? '' : '?'.$query)." HTTP/1.0\r\nHost: localhost\r\n";
            if ($contentType !== '') {
                $head .= "Content-Type: {$contentType}\r\n";
            }
            fwrite($s, $head.'Content-Length: '.strlen($body)."\r\nConnection: close\r\n\r\n".$body);
            $response = stream_get_contents($s);
            fclose($s);
            [, $payload] = explode("\r\n\r\n", $response, 2);
            $data = unserialize(base64_decode($payload));
            if (! is_array($data)) {
                throw new RuntimeException("router answered {$response}");
            }

            return $data;
        };

        $cases = [];
        $add = function (string $name, string $kind, string $method, string $query, string $contentType, string $body) use (&$cases, $send, $tmp): void {
            if ($kind === 'json') {
                $request = Request::create('http://localhost/'.($query === '' ? '' : '?'.$query), $method, [], [], [], ['CONTENT_TYPE' => $contentType], $body);
                $tooMany = false;
            } else {
                $data = $send($method, $query, $contentType, $body);
                $files = function ($v) use (&$files, $tmp) {
                    if (is_array($v) && isset($v['__file'])) {
                        [$name, $type, $size, $error] = $v['__file'];
                        $path = '';
                        if ($error === UPLOAD_ERR_OK) {
                            $path = tempnam($tmp, 'up');
                            $h = fopen($path, 'w');
                            ftruncate($h, $size);
                            fclose($h);
                        }

                        return new UploadedFile($path, $name, $type, $error, true);
                    }

                    return is_array($v) ? array_map($files, $v) : $v;
                };
                // A FileBag refuses the nulls createFromGlobals left for
                // parts without a file; createFromBase's filterFiles drops
                // them (and arrays left empty) anyway, so drop them first.
                $dropEmpty = function (array $a) use (&$dropEmpty): array {
                    foreach ($a as $k => $v) {
                        if (is_array($v)) {
                            $a[$k] = $v = $dropEmpty($v);
                        }
                        if (empty($v)) {
                            unset($a[$k]);
                        }
                    }

                    return $a;
                };
                $serverVars = ['REQUEST_METHOD' => $method, 'QUERY_STRING' => $query];
                if ($contentType !== '') {
                    $serverVars['CONTENT_TYPE'] = $contentType;
                }
                $request = Request::createFromBase(new SymfonyRequest($data['query'], $data['request'], [], [], $dropEmpty($files($data['files'])), $serverVars));
                $tooMany = $data['too_many'];
            }
            $request = app(TrimStrings::class)->handle($request, fn (Request $r) => $r);
            $request = app(ConvertEmptyStringsToNull::class)->handle($request, fn (Request $r) => $r);
            // Pairs double the nesting, and json_encode stops at 512: a
            // result nested deeper than 100 is recorded by its depth.
            $depth = function (mixed $v) use (&$depth): int {
                return is_array($v) ? 1 + max([0, ...array_map($depth, array_values($v))]) : 0;
            };
            $all = $request->all();
            $deep = $depth($all) > 100;
            $cases[] = [
                'name' => $name,
                'kind' => $kind,
                'method' => $method,
                'query' => golden_str($query),
                'raw' => golden_str($kind === 'query' ? $query : $body),
                'content_type' => $contentType,
                'max_input_vars' => 1000,
                'all' => $deep ? null : shape_pairs($all),
                'all_depth' => $depth($all),
                'too_many' => $tooMany,
            ];
        };

        $many = fn (int $n, string $prefix = 'v') => implode('&', array_map(fn ($i) => "{$prefix}{$i}={$i}", range(1, $n)));
        $nest = fn (int $depth) => 'a'.str_repeat('[x]', $depth).'=1';

        $queries = [
            'a=1&b=2', 'a[]=1&a[]=2&a[5]=x&a[]=y', 'a[-5]=x&a[]=y', 'a[9223372036854775807]=x&a[]=y',
            'a[9223372036854775808]=x&a[]=y', 'a[]=1&a[]=2&a=3', 'a=3&a[]=1', 'a[b=1', 'a[b][c=1', 'a[][c=1',
            'a.b%20c=1', '%20a=1&+b=2', 'a[%20]=1&a[%20b]=2', 'a]=1', 'a[b]c=1', 'a[b]]=1', '=x&a=1', '&&a=1&&',
            'a%00b=1&c=x%00y', '01=a&1=b&-1=c&-0=d&1.5=e&+1=f', 'z=1&a=2&5=3&2=4', '[]=x&b=1', 'a[]b=1',
            'a%5Bb%5D=1', 'a[b.c]=1', 'a[b[c]=1', 'a%20b[c%20d]=1', '%C5%BF=1', 'a=%ZZ&b=%2&c=%', 'a=1+2&b=%2B',
            'a&b=&c', 'name=+Ada+&password=+p+&email=&password_confirmation=+&user[password]=+u+',
            'q=%E3%80%80&t=%C2%A0x%C2%A0', 'a=%FF&%FE=1', 'a[x]=1&a[x][]=2&a[x][y]=3', 'a[]=&a[]=+&a[]=0',
            $nest(63), $nest(64), $nest(65), 'b=1&'.$nest(65), 'a=keep&'.$nest(65), 'a[0]=1&'.$nest(65),
            $many(1000), $many(1001), str_repeat('&', 5).$many(1000), '=1&'.$many(1000),
        ];
        foreach ($queries as $i => $q) {
            $add("query {$i}", 'query', 'GET', $q, '', '');
        }

        $urlencoded = 'application/x-www-form-urlencoded';
        $forms = [
            'a=1&&b=2&=3&c', 'a=1&', 'a=1&&', '&a=1', 'a[]=1&a[]=2&a[5]=x&a[]=y', 'a[b=1', 'a.b c=1',
            'a%00b=1&c=x%00y', 'name=+Ada+&password=+p+&email=&title=%20%20', 'clippings[]=&clippings[]=+https%3A%2F%2Fexample.com+',
            '_method=patch&_token=abc', 'a=%FF', $nest(64), $nest(65),
            $many(999), $many(1000), $many(1001), $many(1002), '&&'.$many(1000), '&&'.$many(999),
        ];
        foreach ($forms as $i => $body) {
            $add("form {$i}", 'form', 'POST', '', $urlencoded, $body);
        }
        $add('form with query', 'form', 'POST', 'a=q&b=q&c[]=1', $urlencoded, 'a=b&c=&d=d');
        $add('form charset', 'form', 'POST', '', $urlencoded.'; charset=UTF-8', 'a=1');
        $add('form uppercase type', 'form', 'POST', '', 'APPLICATION/X-WWW-FORM-URLENCODED', 'a=1');
        $add('form type with comma', 'form', 'POST', '', $urlencoded.',x', 'a=1');
        $add('form unknown type', 'form', 'POST', '', $urlencoded.'x', 'a=1');
        $add('form text plain', 'form', 'POST', '', 'text/plain', 'a=1');
        $add('form no type', 'form', 'POST', '', '', 'a=1');
        $add('form patch', 'form', 'PATCH', '', $urlencoded, 'a=1&b[]=2');
        $add('form patch 1001', 'form', 'PATCH', '', $urlencoded, $many(1001));
        $add('form patch no type', 'form', 'PATCH', '', '', 'a=1');
        $add('form delete', 'form', 'DELETE', '', $urlencoded, 'a=1');
        $add('form get body', 'form', 'GET', 'q=1', $urlencoded, 'a=1');

        $boundary = 'GoldenBoundary7MA4YWxk';
        $multipart = function (array $parts) use ($boundary): string {
            $body = '';
            foreach ($parts as $p) {
                $body .= "--{$boundary}\r\nContent-Disposition: form-data; name=\"{$p[0]}\"";
                if (array_key_exists('filename', $p)) {
                    $body .= "; filename=\"{$p['filename']}\"";
                }
                $body .= "\r\n";
                if (isset($p['type'])) {
                    $body .= "Content-Type: {$p['type']}\r\n";
                }
                $body .= "\r\n".$p[1]."\r\n";
            }

            return $body."--{$boundary}--\r\n";
        };
        $mp = 'multipart/form-data; boundary='.$boundary;
        $png = "\x89PNG\r\n\x1a\n";
        $bodies = [
            'text' => [['name', '  Ada  '], ['password', ' p '], ['empty', '']],
            'file' => [['chunk', $png.'data', 'filename' => 'a.png', 'type' => 'image/png'], ['chunk_index', '0']],
            'empty file name' => [['chunk', '', 'filename' => ''], ['chunk_index', '1']],
            'empty file' => [['chunk', '', 'filename' => 'e.txt', 'type' => 'text/plain']],
            'no part type' => [['chunk', 'x', 'filename' => 'x.bin']],
            'path in file name' => [['f', 'x', 'filename' => 'dir/sub/x.txt', 'type' => 'text/plain']],
            'media list' => [['media[]', 'a', 'filename' => 'a.jpg', 'type' => 'image/jpeg'], ['media[]', '', 'filename' => ''],
                ['media[]', 'c', 'filename' => 'c.jpg', 'type' => 'image/jpeg'], ['title', 't']],
            'nested files' => [['d[k][]', 'a', 'filename' => 'a.txt', 'type' => 'text/plain'], ['d[k][]', 'b', 'filename' => 'b.txt', 'type' => 'text/plain'], ['d[j]', 'c', 'filename' => 'c.txt']],
            'text and file same name' => [['c[]', 'text'], ['c[]', 'f', 'filename' => 'f.txt', 'type' => 'text/plain']],
            'file then text' => [['f', 'x', 'filename' => 'f.txt'], ['f', 'text']],
            'blank text then file' => [['f', '   '], ['f', 'x', 'filename' => 'f.txt']],
            'empty file list' => [['media[]', '', 'filename' => ''], ['media[]', '', 'filename' => '']],
            'too big' => [['chunk', str_repeat('x', 2 * 1024 * 1024 + 1), 'filename' => 'big.bin', 'type' => 'application/octet-stream'], ['chunk_index', '0']],
            'many text' => array_map(fn ($i) => ["v{$i}", (string) $i], range(1, 1001)),
            'many text and a file' => [...array_map(fn ($i) => ["v{$i}", (string) $i], range(1, 1000)), ['f', 'x', 'filename' => 'f.txt']],
        ];
        foreach ($bodies as $name => $parts) {
            $add("multipart {$name}", 'multipart', 'POST', '', $mp, $multipart($parts));
        }
        $add('multipart patch', 'multipart', 'PATCH', '', $mp, $multipart([['a', ' 1 '], ['f', 'x', 'filename' => 'f.txt']]));

        $jsonType = 'application/json';
        $jsons = [
            '{"name":"  Ada  ","n":5,"f":1.50,"big":12345678901234567890,"e":1e25,"neg":-0,"negf":-0.0,"t":true,"z":null,"s":"","a":[" x ","",3]}',
            '[1,2,{"a":"b"}]', '"x"', '5', 'true', 'false', 'null', '0', '', '{}', '[]', '{"a":1,"b":2,"a":3}',
            '{"5":1,"05":2,"-1":3,"":4}', '{"a":1} x', '{"a":', "{\"a\":\"\xff\"}", '"\ud800"', '"😀"',
            '{"a":"\u0000b"}', ' {"a":1} ', str_repeat('[', 511).str_repeat(']', 511), str_repeat('[', 512).str_repeat(']', 512),
            '{"password":" p ","_method":" put "}', '{"a":[1,{"b":[]}]}', '{"a":1.0,"b":1e2,"c":0.1,"d":1E-7}',
        ];
        foreach ($jsons as $i => $body) {
            $add("json {$i}", 'json', 'POST', '', $jsonType, $body);
        }
        $add('json with query', 'json', 'POST', 'a=q&q=1', $jsonType, '{"a":"b"}');
        $add('json plus type', 'json', 'POST', '', 'application/vnd.api+json', '{"a":1}');
        $add('json get', 'json', 'GET', 'q=1', $jsonType, '{"a":1}');

        return ['cases' => $cases];
    } finally {
        proc_terminate($server);
        proc_close($server);
    }
});
