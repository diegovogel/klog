<?php

// assets.json: what go/internal/web/static ports from the asset route.
//
//   - "version" and "files": App\Services\AssetManifest over the real
//     resources/css and resources/js folders, as the app binds it.
//   - "responses": requests run in process through the HTTP kernel: the
//     versioned files with GET and HEAD, single, multi and unsatisfiable
//     ranges, If-Range, If-Modified-Since, and the 404s of an old version, a
//     non-asset path and a dotfile. Headers are as the response holds them
//     after every middleware, without Date, Last-Modified and Set-Cookie,
//     which change from run to run. The If-Range case sends the file's own
//     Last-Modified value, so a port can reuse it as the file's time.
//   - "pwa_manifest": the bytes and Content-Type of GET /manifest.webmanifest.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\AssetManifest;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Http\Request;

return golden_script(function (): array {
    $manifest = app(AssetManifest::class);
    $version = $manifest->version();
    $files = array_keys($manifest->files());

    $kernel = app(Kernel::class);
    $send = function (string $method, string $path, array $headersIn) use ($kernel): array {
        $server = [];
        foreach ($headersIn as $name => $value) {
            $server['HTTP_'.strtoupper(str_replace('-', '_', $name))] = $value;
        }
        $request = Request::create('http://localhost'.$path, $method, [], [], [], $server);
        $response = $kernel->handle($request);
        ob_start();
        $response->sendContent();
        $body = (string) ob_get_clean();
        $kernel->terminate($request, $response);

        $headers = [];
        foreach ($response->headers->allPreserveCaseWithoutCookies() as $name => $values) {
            if (in_array(strtolower($name), ['date', 'last-modified', 'set-cookie'], true)) {
                continue;
            }
            $headers[$name] = implode(', ', $values);
        }

        return [
            'status' => $response->getStatusCode(),
            'headers' => $headers,
            'body' => $body,
            'last_modified' => $response->headers->get('Last-Modified'),
        ];
    };

    $css = "/assets/{$version}/css/app.css";
    $js = "/assets/{$version}/js/app.js";
    $lastModified = $send('GET', $css, [])['last_modified'];

    $cases = [
        ['get css', 'GET', $css, []],
        ['get js', 'GET', $js, []],
        ['head css', 'HEAD', $css, []],
        ['range', 'GET', $css, ['Range' => 'bytes=0-9']],
        ['range open end', 'GET', $css, ['Range' => 'bytes=10-']],
        ['range suffix', 'GET', $css, ['Range' => 'bytes=-5']],
        ['range suffix longer than the file', 'GET', $css, ['Range' => 'bytes=-99999999']],
        ['range end past the file', 'GET', $css, ['Range' => 'bytes=5-99999999']],
        ['range upper case unit', 'GET', $css, ['Range' => 'BYTES=0-3']],
        ['range start after end', 'GET', $css, ['Range' => 'bytes=9-3']],
        ['range unsatisfiable', 'GET', $css, ['Range' => 'bytes=99999999-99999999']],
        ['range start past the file, open end', 'GET', $css, ['Range' => 'bytes=99999999-']],
        ['multi range', 'GET', $css, ['Range' => 'bytes=0-3,5-9']],
        ['range other unit', 'GET', $css, ['Range' => 'items=0-3']],
        ['range empty', 'GET', $css, ['Range' => 'bytes=-']],
        ['range on head', 'HEAD', $css, ['Range' => 'bytes=0-9']],
        ['if-range matches', 'GET', $css, ['Range' => 'bytes=0-9', 'If-Range' => $lastModified]],
        ['if-range differs', 'GET', $css, ['Range' => 'bytes=0-9', 'If-Range' => 'Thu, 01 Jan 1970 00:00:00 GMT']],
        ['if-modified-since', 'GET', $css, ['If-Modified-Since' => 'Fri, 01 Jan 2100 00:00:00 GMT']],
        ['old version', 'GET', '/assets/0000000000000000/css/app.css', []],
        ['not an asset', 'GET', "/assets/{$version}/secret.txt", []],
        ['dotfile', 'GET', "/assets/{$version}/css/.hidden.css", []],
        ['traversal', 'GET', "/assets/{$version}/css/../css/app.css", []],
    ];

    $responses = [];
    foreach ($cases as [$name, $method, $path, $headersIn]) {
        $r = $send($method, $path, $headersIn);
        $responses[] = [
            'name' => $name,
            'method' => $method,
            'path' => $path,
            'headers_in' => (object) $headersIn,
            'status' => $r['status'],
            'headers' => (object) $r['headers'],
            'body_sha256' => hash('sha256', $r['body']),
        ];
    }

    $pwa = $send('GET', '/manifest.webmanifest', []);

    return [
        'version' => $version,
        'files' => $files,
        'responses' => $responses,
        'pwa_manifest' => [
            'app_name' => config('app.name'),
            'content_type' => $pwa['headers']['Content-Type'],
            'body' => golden_str($pwa['body']),
        ],
    ];
});
