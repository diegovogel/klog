<?php

// mimetypes.json: the MimeType enum and what PHP detects and stores for an
// uploaded file, for go/internal/media (Types, Lookup, Normalize,
// AcceptedValues, AcceptAttribute, LabelsByMediaType, Resolve,
// NeedsOptimization, GuessExtension, Sniff).
//
// "table" is every case in declaration order; "resolve" is
// MimeType::resolve over every pair of "probes" (the values, the aliases and
// a few strings that are neither), with "normalize" of each probe;
// "needs_optimization" is MediaOptimizationService::needsOptimization of a
// media row of each probe; "extensions" is Symfony's
// MimeTypes::getExtensions($mime)[0] (UploadedFile::guessExtension) of each
// probe and each detected type.
//
// "samples" are files built here: every supported format (two shapes where
// libmagic has two rules), the audio-only WebM and MP4 cases (their claimed
// type), cases whose deciding bytes lie past the first 512 bytes, and near
// misses (text, PDF, SVG, an HLS playlist, HTML, PHP, truncated headers,
// empty). For each: the bytes, the client's name and type, "finfo" (PHP's
// bundled libmagic, FILEINFO_MIME_TYPE), "detected" (UploadedFile::getMimeType,
// which the mimetypes rule reads), "guessed_extension", whether the mimetypes
// rule passes, and what MediaStorageService::storeForMemory writes ("stored":
// mime_type, type, processing_status, order, original_filename, the path with
// the UUID as <uuid>), or the class of what it throws. Each store runs in a
// transaction that is rolled back, so no optimization job is queued.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Enums\MimeType;
use App\Models\Media;
use App\Models\Memory;
use App\Models\User;
use App\Services\MediaOptimizationService;
use App\Services\MediaStorageService;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Queue;
use Illuminate\Support\Facades\Validator;
use Symfony\Component\Mime\MimeTypes;

return golden_script(function (): array {
    if (Artisan::call('migrate', ['--force' => true]) !== 0) {
        throw new RuntimeException('migrate failed: '.Artisan::output());
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));
    // The sync queue keeps an afterCommit job until the commit, so the
    // rollback below drops it: no optimizer runs on these bytes.
    $ran = 0;
    Queue::before(function () use (&$ran): void {
        $ran++;
    });

    $table = array_map(fn (MimeType $case): array => [
        'name' => $case->name,
        'value' => $case->value,
        'label' => $case->label(),
        'media_type' => $case->mediaType()->value,
        'extensions' => $case->extensions(),
        'extension' => $case->extension(),
    ], MimeType::cases());

    $probes = array_values(array_unique(array_merge(MimeType::acceptedValues(), [
        'IMAGE/JPEG', ' image/png ', 'audio/mp4; codecs="mp4a.40.2"', 'Audio/X-M4A;x=y', 'video/webm;codecs=opus',
        'audio/x-wav', 'video/x-matroska', 'application/octet-stream', 'text/plain', 'image/svg+xml', 'image/jpg ',
        'audio/x-mpegurl', 'application/x-empty', '', ';', 'image/png;', ' ; image/png',
    ])));

    $optimizer = app(MediaOptimizationService::class);
    $mimeTypes = MimeTypes::getDefault();
    $extension = fn (string $mime): ?string => $mimeTypes->getExtensions($mime)[0] ?? null;

    $normalize = [];
    $needs = [];
    $extensions = [];
    foreach ($probes as $p) {
        $normalize[] = [$p, MimeType::normalize($p)];
        $needs[] = [$p, $optimizer->needsOptimization(new Media(['mime_type' => $p]))];
        $extensions[$p] = $extension($p);
    }
    $resolve = [];
    foreach ($probes as $detected) {
        foreach ($probes as $claimed) {
            $resolve[] = [$detected, $claimed, MimeType::resolve($detected, $claimed)?->value];
        }
    }

    // ISO BMFF boxes, EBML elements, RIFF chunks.
    $box = fn (string $type, string $body): string => pack('N', 8 + strlen($body)).$type.$body;
    $ftyp = fn (string $major, array $compatible): string => $box('ftyp', $major."\0\0\0\0".implode('', $compatible));
    $ebml = function (int $id, string $payload): string {
        $n = strlen($payload);
        $size = $n < 127 ? chr(0x80 | $n) : "\x01".substr(pack('J', $n), 1);

        return ltrim(pack('N', $id), "\0").$size.$payload;
    };
    $matroska = fn (string $docType, string $void = ''): string => $ebml(0x1A45DFA3,
        $ebml(0x4286, "\x01").$ebml(0x42F7, "\x01").$ebml(0x42F2, "\x04").$ebml(0x42F3, "\x08")
        .($void === '' ? '' : $ebml(0xEC, $void))
        .$ebml(0x4282, $docType).$ebml(0x4287, "\x04").$ebml(0x4285, "\x02")).$ebml(0x18538067, '');
    $wav = 'RIFF'.pack('V', 36).'WAVE'.'fmt '.pack('VvvVVvv', 16, 1, 1, 8000, 16000, 2, 16).'data'.pack('V', 0);
    $webp = 'RIFF'.pack('V', 26).'WEBP'.'VP8 '.pack('V', 14)."\x30\x01\x00\x9d\x01\x2a\x01\x00\x01\x00\x02\x00\x34\x25";
    $mp3Frame = "\xFF\xFB\x90\x64".str_repeat("\0", 413);
    $png = base64_decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==');
    $jpeg = "\xFF\xD8\xFF\xE0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xFF\xD9";

    // [name, bytes, client name, client type]
    $samples = [
        ['jpeg jfif', $jpeg, 'a.jpg', 'image/jpeg'],
        ['jpeg exif', "\xFF\xD8\xFF\xE1\x00\x16Exif\x00\x00MM\x00\x2A\x00\x00\x00\x08\x00\x00\x00\x00\x00\x00\xFF\xD9", 'IMG_1.JPG', 'image/jpeg'],
        ['png', $png, 'a.png', 'image/png'],
        ['gif', "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;", 'a.gif', 'image/gif'],
        ['gif87a', "GIF87a\x01\x00\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;", 'old.gif', 'image/gif'],
        ['webp', $webp, 'a.webp', 'image/webp'],
        ['heic', $ftyp('heic', ['mif1', 'heic']), 'IMG_1.HEIC', 'image/heic'],
        ['heix', $ftyp('heix', ['mif1', 'heix']), 'b.heic', 'image/heic'],
        ['heif', $ftyp('mif1', ['mif1', 'heic']), 'c.heif', 'image/heif'],
        ['avif', $ftyp('avif', ['mif1', 'avif', 'miaf']), 'd.avif', 'image/avif'],
        ['quicktime ftyp', $ftyp('qt  ', ['qt  ']), 'IMG_1.MOV', 'video/quicktime'],
        ['quicktime moov', $box('moov', $box('mvhd', str_repeat("\0", 100))), 'e.mov', 'video/quicktime'],
        ['quicktime wide mdat', $box('wide', '').$box('mdat', str_repeat("\0", 16)), 'f.mov', 'video/quicktime'],
        ['mp4 isom', $ftyp('isom', ['isom', 'iso2', 'mp41']), 'g.mp4', 'video/mp4'],
        ['mp4 mp42', $ftyp('mp42', ['mp42', 'isom']), 'h.mp4', 'video/mp4'],
        ['mp4 claimed audio', $ftyp('isom', ['isom', 'iso2', 'mp41']), 'voice.mp4', 'audio/mp4'],
        ['m4a', $ftyp('M4A ', ['M4A ', 'mp42', 'isom']), 'i.m4a', 'audio/x-m4a'],
        ['m4a claimed mp4 audio', $ftyp('M4A ', ['M4A ', 'mp42', 'isom']), 'j.m4a', 'audio/mp4'],
        ['webm', $matroska('webm'), 'k.webm', 'video/webm'],
        ['webm claimed audio', $matroska('webm'), 'voice.webm', 'audio/webm'],
        ['webm claimed audio with codecs', $matroska('webm'), 'blob', 'audio/webm;codecs=opus'],
        ['matroska', $matroska('matroska'), 'l.mkv', 'video/x-matroska'],
        ['mp3 id3', "ID3\x04\x00\x00\x00\x00\x00\x00".$mp3Frame, 'm.mp3', 'audio/mpeg'],
        ['mp3 frames', $mp3Frame.$mp3Frame, 'n.mp3', 'audio/mp3'],
        ['wav', $wav, 'o.wav', 'audio/wav'],
        ['wav claimed x-wav', $wav, 'p.wav', 'audio/x-wav'],
        ['jpeg claimed png', $jpeg, 'q.png', 'image/png'],
        ['png named php', $png, 'shell.php', 'image/png'],
        ['png no client type', $png, 'r.png', null],
        ['webm doctype past 512 bytes', $matroska('webm', str_repeat("\0", 600)), 's.webm', 'video/webm'],
        ['mp3 frames past 512 bytes', str_repeat("\0", 600).$mp3Frame.$mp3Frame, 't.mp3', 'audio/mpeg'],
        ['mp4 ftyp after a free box', $box('free', str_repeat("\0", 600)).$ftyp('isom', ['isom']), 'u.mp4', 'video/mp4'],
        ['id3 tag over 512 bytes', "ID3\x04\x00\x00\x00\x00\x05\x00".str_repeat("\0", 640).$mp3Frame, 'v.mp3', 'audio/mpeg'],
        ['text', "hello world\n", 'w.txt', 'text/plain'],
        ['text named jpg', "hello world\n", 'x.jpg', 'image/jpeg'],
        ['pdf', "%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\n%%EOF\n", 'y.pdf', 'application/pdf'],
        ['svg', '<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>', 'z.svg', 'image/svg+xml'],
        ['svg named png', '<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"></svg>', 'img.png', 'image/png'],
        ['hls playlist named mov', "#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:10,\nfile:///etc/passwd\n#EXT-X-ENDLIST\n", 'clip.mov', 'video/quicktime'],
        ['html', "<!DOCTYPE html><html><body>x</body></html>", 'page.html', 'text/html'],
        ['php', "<?php echo 1;\n", 'shell.phtml', 'image/png'],
        ['png truncated', "\x89PNG\r\n\x1a\n", 'trunc.png', 'image/png'],
        ['jpeg truncated', "\xFF\xD8", 'trunc.jpg', 'image/jpeg'],
        ['jpeg marker only', "\xFF\xD8\xFF", 'trunc2.jpg', 'image/jpeg'],
        ['riff truncated', 'RIFF', 'trunc.wav', 'audio/wav'],
        ['riff webp truncated', 'RIFF'.pack('V', 4).'WEBP', 'trunc.webp', 'image/webp'],
        ['ftyp truncated', "\0\0\0\x18ftyp", 'trunc.mp4', 'video/mp4'],
        ['ebml truncated', "\x1A\x45\xDF\xA3", 'trunc.webm', 'video/webm'],
        ['zeros', str_repeat("\0", 32), 'zeros.bin', 'application/octet-stream'],
        ['empty', '', 'empty.jpg', 'image/jpeg'],
    ];

    $user = User::factory()->create(['name' => 'Golden']);
    $rule = (new App\Http\Requests\StoreMemoryRequest)->rules()['media.*'];
    $storage = app(MediaStorageService::class);
    $dir = storage_path('golden-mimetypes');
    if (! is_dir($dir) && ! mkdir($dir, 0o700, true)) {
        throw new RuntimeException("cannot make {$dir}");
    }

    $out = [];
    foreach ($samples as $i => [$name, $bytes, $clientName, $clientType]) {
        $path = "{$dir}/sample-{$i}";
        file_put_contents($path, $bytes);
        $file = new UploadedFile($path, $clientName, $clientType, UPLOAD_ERR_OK, true);
        $finfo = (new finfo(FILEINFO_MIME_TYPE))->file($path);
        $detected = $file->getMimeType();
        $guessed = $file->guessExtension();
        $extensions[$detected] = $extension($detected);
        $passes = Validator::make(['media' => [$file]], ['media.*' => $rule])->passes();

        DB::beginTransaction();
        try {
            $memory = Memory::factory()->create(['user_id' => $user->id, 'title' => 't', 'content' => null, 'memory_date' => '2026-01-15']);
            $media = $storage->storeForMemory($memory, [$file])[0]->fresh();
            $uuid = $media->filename;
            if (preg_match('/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/', $uuid) !== 1) {
                throw new RuntimeException("{$name}: filename {$uuid} is not a version 4 UUID");
            }
            $stored = [
                'mime_type' => $media->mime_type,
                'type' => $media->type,
                'processing_status' => $media->processing_status->value,
                'order' => $media->order,
                'original_filename' => golden_str($media->original_filename),
                'size' => $media->size,
                'path' => str_replace($uuid, '<uuid>', $media->path),
            ];
            $error = null;
        } catch (Throwable $e) {
            $stored = null;
            $error = get_class($e);
        } finally {
            DB::rollBack();
        }
        unlink($path);

        $out[] = [
            'name' => $name,
            'bytes' => ['b64' => base64_encode($bytes)],
            'client_name' => $clientName,
            'client_type' => $clientType,
            'finfo' => $finfo,
            'detected' => $detected,
            'guessed_extension' => $guessed,
            'passes_rule' => $passes,
            'stored' => $stored,
            'store_error' => $error,
        ];
    }
    if ($ran !== 0) {
        throw new RuntimeException('a rolled-back store queued an optimization job');
    }
    ksort($extensions, SORT_STRING);

    return [
        'table' => $table,
        'accepted_values' => MimeType::acceptedValues(),
        'accept_attribute' => MimeType::acceptAttribute(),
        'labels_by_media_type' => MimeType::labelsByMediaType(),
        'probes' => $probes,
        'normalize' => $normalize,
        'resolve' => $resolve,
        'needs_optimization' => $needs,
        'extensions' => array_map(fn ($k, $v) => [$k, $v], array_keys($extensions), array_values($extensions)),
        'samples' => $out,
    ];
});
