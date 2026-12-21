<?php

// media_headers.json: GET /media/{filename} (MediaController@show) as a
// signed-in member gets it, for go/internal/web (the media.show handler).
//
// Each media row is written with its file on the local disk (as the app
// stores uploads) and the file's time set to "mtime", so Last-Modified is
// stable and a port can give its file the same time. Every case runs in
// process through the HTTP kernel; "headers" are as the response holds them
// after every middleware, without Date and Set-Cookie (the session cookie).
// "rows" lists the media rows in id order, each with the bytes of its file
// (null when the row has none on disk), so a port can write the same rows.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Enums\MediaType;
use App\Models\Media;
use App\Models\Memory;
use App\Models\User;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Http\Request;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Storage;

return golden_script(function (): array {
    $code = Artisan::call('migrate', ['--force' => true]);
    if ($code !== 0) {
        throw new RuntimeException("migrate exited {$code}:\n".Artisan::output());
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));
    $mtime = Carbon::parse('2026-01-10 08:30:00', 'UTC')->getTimestamp();

    $member = User::factory()->create(['name' => 'Golden', 'email' => 'golden@example.test']);
    $memory = Memory::factory()->for($member)->create();
    $disk = Storage::disk('local');

    // A body whose every range is distinct.
    $body = substr(str_repeat('0123456789abcdefghijklmnopqrstuvwxyz', 30), 0, 1000);

    // [key, filename, original_filename, mime_type, file contents or null, trashed]
    $specs = [
        ['photo', '0190a1b2-0000-7000-8000-000000000001', 'family-photo.jpg', 'image/jpeg', $body, false],
        ['quoted', '0190a1b2-0000-7000-8000-000000000002', 'say "cheese".jpg', 'image/jpeg', 'quoted', false],
        ['backslash', '0190a1b2-0000-7000-8000-000000000003', 'back\\slash.jpg', 'image/jpeg', 'backslash', false],
        ['accented', '0190a1b2-0000-7000-8000-000000000004', 'été.jpg', 'image/jpeg', 'accented', false],
        ['control', '0190a1b2-0000-7000-8000-000000000005', "a\r\nX-Injected: yes\nb\r\0.jpg", 'image/jpeg', 'control', false],
        ['other controls', '0190a1b2-0000-7000-8000-000000000016', "a\tb\x01c.jpg", 'image/jpeg', 'other controls', false],
        ['video', '0190a1b2-0000-7000-8000-000000000006', 'clip.MOV', 'video/quicktime', 'video', false],
        ['audio', '0190a1b2-0000-7000-8000-000000000007', 'voice.m4a', 'audio/mp4', 'audio', false],
        ['unknown', '0190a1b2-0000-7000-8000-000000000008', 'odd.bin', 'application/x-malicious', 'unknown', false],
        ['parameters', '0190a1b2-0000-7000-8000-000000000009', 'clip.mp4', 'video/mp4; codecs=avc1', 'parameters', false],
        ['alias', '0190a1b2-0000-7000-8000-000000000010', 'photo.jpg', 'image/jpg', 'alias', false],
        ['empty', '0190a1b2-0000-7000-8000-000000000011', 'empty.mp4', 'video/mp4', '', false],
        ['missing file', '0190a1b2-0000-7000-8000-000000000012', 'gone.jpg', 'image/jpeg', null, false],
        ['trashed', '0190a1b2-0000-7000-8000-000000000013', 'trashed.jpg', 'image/jpeg', 'trashed', true],
        ['duplicate first', '0190a1b2-0000-7000-8000-000000000014', 'first.jpg', 'image/jpeg', 'first of two', false],
        ['duplicate second', '0190a1b2-0000-7000-8000-000000000014', 'second.jpg', 'image/jpeg', 'second of two', false],
        ['duplicate trashed lower', '0190a1b2-0000-7000-8000-000000000015', 'trashed-first.jpg', 'image/jpeg', 'trashed first', true],
        ['duplicate live higher', '0190a1b2-0000-7000-8000-000000000015', 'live-second.jpg', 'image/jpeg', 'live second', false],
    ];

    $rows = [];
    $filenames = [];
    foreach ($specs as $i => [$key, $filename, $original, $mime, $contents, $trashed]) {
        $path = 'uploads/2026/01/'.$filename.'-'.($i + 1).'.bin';
        $media = Media::factory()->create([
            'filename' => $filename,
            'original_filename' => $original,
            'mime_type' => $mime,
            'disk' => 'local',
            'path' => $path,
            'type' => MediaType::IMAGE->value,
            'size' => strlen($contents ?? ''),
            'mediable_id' => $memory->id,
            'mediable_type' => $memory->getMorphClass(),
        ]);
        if ($contents !== null) {
            $disk->put($path, $contents);
            if (! touch($disk->path($path), $mtime)) {
                throw new RuntimeException("touch {$path} failed");
            }
        }
        if ($trashed) {
            $media->delete();
        }
        $rows[] = [
            'key' => $key,
            'id' => $media->id,
            'filename' => $filename,
            'original_filename' => golden_str($original),
            'mime_type' => $mime,
            'path' => $path,
            'file' => $contents === null ? null : golden_str($contents),
            'trashed' => $trashed,
        ];
        $filenames[$key] = $filename;
    }
    clearstatcache();

    $kernel = app(Kernel::class);
    $send = function (string $method, string $path, array $headersIn) use ($kernel, $member): array {
        $server = [];
        foreach ($headersIn as $name => $value) {
            $server['HTTP_'.strtoupper(str_replace('-', '_', $name))] = $value;
        }
        $request = Request::create('http://localhost'.$path, $method, [], [], [], $server);
        Auth::guard('web')->setUser($member);
        try {
            $response = $kernel->handle($request);
            ob_start();
            $response->sendContent();
            $body = (string) ob_get_clean();
            $kernel->terminate($request, $response);
        } finally {
            Auth::guard('web')->forgetUser();
        }

        $headers = [];
        foreach ($response->headers->allPreserveCaseWithoutCookies() as $name => $values) {
            if (strtolower($name) === 'date') {
                continue;
            }
            $headers[$name] = implode(', ', $values);
        }

        return ['status' => $response->getStatusCode(), 'headers' => $headers, 'body' => $body];
    };

    $lastModified = gmdate('D, d M Y H:i:s', $mtime).' GMT';
    $html = ['Accept' => 'text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8'];
    $json = ['Accept' => 'application/json'];

    // [name, method, row key (or a filename no row has), request headers]
    $cases = [
        ['get', 'GET', 'photo', []],
        ['head', 'HEAD', 'photo', []],
        ['range 0-99', 'GET', 'photo', ['Range' => 'bytes=0-99']],
        ['range 10-14', 'GET', 'photo', ['Range' => 'bytes=10-14']],
        ['range open end', 'GET', 'photo', ['Range' => 'bytes=20-']],
        ['range suffix', 'GET', 'photo', ['Range' => 'bytes=-3']],
        ['range end past the file', 'GET', 'photo', ['Range' => 'bytes=999-1999']],
        ['range start past the file', 'GET', 'photo', ['Range' => 'bytes=1000-1999']],
        ['range not a number', 'GET', 'photo', ['Range' => 'bytes=abc']],
        ['range list', 'GET', 'photo', ['Range' => 'bytes=0-1,3-4']],
        ['range start after end', 'GET', 'photo', ['Range' => 'bytes=5-2']],
        ['range empty suffix', 'GET', 'photo', ['Range' => 'bytes=-0']],
        ['range other unit', 'GET', 'photo', ['Range' => 'items=0-1']],
        ['range on head', 'HEAD', 'photo', ['Range' => 'bytes=0-99']],
        ['if-range matches', 'GET', 'photo', ['Range' => 'bytes=0-9', 'If-Range' => $lastModified]],
        ['if-range differs', 'GET', 'photo', ['Range' => 'bytes=0-9', 'If-Range' => 'Thu, 01 Jan 1970 00:00:00 GMT']],
        ['if-modified-since equal', 'GET', 'photo', ['If-Modified-Since' => $lastModified]],
        ['name with quotes', 'GET', 'quoted', []],
        ['name with a backslash', 'GET', 'backslash', []],
        ['name with accents', 'GET', 'accented', []],
        ['name with CR, LF and NUL', 'GET', 'control', []],
        ['name with a tab and a control byte', 'GET', 'other controls', []],
        ['video', 'GET', 'video', []],
        ['audio', 'GET', 'audio', []],
        ['unknown mime', 'GET', 'unknown', []],
        ['mime with parameters', 'GET', 'parameters', []],
        ['mime alias', 'GET', 'alias', []],
        ['empty file', 'GET', 'empty', []],
        ['empty file with a range', 'GET', 'empty', ['Range' => 'bytes=0-']],
        ['duplicate filename', 'GET', 'duplicate first', []],
        ['duplicate filename, lower id trashed', 'GET', 'duplicate trashed lower', []],
        ['no such filename (json)', 'GET', 'nonexistent-uuid', $json],
        ['no such filename (html)', 'GET', 'nonexistent-uuid', $html],
        ['file missing from disk (json)', 'GET', 'missing file', $json],
        ['file missing from disk (html)', 'GET', 'missing file', $html],
        ['trashed (json)', 'GET', 'trashed', $json],
        ['encoded slash in the filename (json)', 'GET', 'a/b', $json],
    ];

    $responses = [];
    foreach ($cases as [$name, $method, $key, $headersIn]) {
        $path = '/media/'.rawurlencode($filenames[$key] ?? $key);
        $r = $send($method, $path, $headersIn);
        $responses[] = [
            'name' => $name,
            'method' => $method,
            'path' => $path,
            'headers_in' => (object) $headersIn,
            'status' => $r['status'],
            'headers' => (object) $r['headers'],
            'body' => golden_str($r['body']),
        ];
    }

    return ['mtime' => gmdate('Y-m-d\TH:i:s\Z', $mtime), 'rows' => $rows, 'responses' => $responses];
});
