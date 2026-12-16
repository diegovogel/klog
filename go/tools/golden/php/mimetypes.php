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
//
// "sniff" is finfo alone over more byte strings, for Sniff: the order in
// which libmagic tries two rules that match the same bytes, the rules that
// match and end the search without a type (RIFF, ID3, ftyp), ftyp brands
// matched as prefixes, the EBML DocType search window, the ID3 test that
// goes on after the tag, more near misses, and rules for other formats that
// outrank a supported one for the same bytes (the tar test, the DOS and FAT
// boot sectors, box sizes that read as other magic numbers, two-byte tests
// in an MPEG frame). "id3_reach" is finfo of an
// MPEG frame after an ID3 tag of tag_size bytes, at the end of the 7 MiB
// libmagic reads; "id3_nesting" is finfo and getMimeType of a frame after
// n empty ID3 tags in a row (libmagic gives up at 50), or the class and
// message of what they throw. "realistic" is finfo over count files of
// each kind (a real header, then 1 to 3000 bytes of a SHA-256 counter
// stream standing in for compressed data): the answer most of them get,
// the index and answer of the others, and the SHA-256 of the files (each
// after its 4-byte big-endian length), so Go can rebuild the same files.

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
    $realisticFile = function (string $kind, int $i): string {
        $buf = '';
        $block = 0;
        $take = function (int $n) use (&$buf, &$block, $kind, $i): string {
            while (strlen($buf) < $n) {
                $buf .= hash('sha256', "klog-mimetypes|{$kind}|{$i}|{$block}", true);
                $block++;
            }
            $out = substr($buf, 0, $n);
            $buf = substr($buf, $n);

            return $out;
        };
        $pick = fn (array $from) => $from[ord($take(1)) % count($from)];
        $frame = fn (array $second, array $rates): string => "\xFF".chr($pick($second)).chr($pick($rates) | (ord($take(1)) % 3) << 2)
            .chr($pick([0x64, 0x44, 0x04, 0xC4, 0x00, 0x40]));
        $head = match ($kind) {
            'mp3v1' => $frame([0xFB], [0x90, 0x50, 0xA0, 0xB0, 0xE0, 0x40, 0x80]),
            'mp3v2' => $frame([0xF3], [0x90, 0x50, 0x60, 0x40, 0x80]),
            'mpeg' => $frame([0xFD, 0xFC, 0xF5, 0xF7, 0xE3, 0xE2, 0xF2], [0x90, 0x50, 0x60, 0x40, 0x80]),
            'id3mp3' => "ID3\x04\0\0\0\0\0\x20".$take(32)."\xFF\xFB\x90\x64",
            'jpeg' => "\xFF\xD8\xFF".$pick(["\xE0", "\xE1", "\xDB", "\xEE"]),
            'png' => "\x89PNG\r\n\x1A\n\0\0\0\x0DIHDR",
            'gif' => 'GIF89a',
            'mp4' => "\0\0\0".chr($pick([0x18, 0x1C, 0x20, 0x14, 0x24, 0x2C])).'ftyp'.$pick(['isom', 'mp42', 'qt  ', 'M4A ', 'heic', 'avif', 'mif1'])."\0\0\0\0",
            'mov' => "\0\0".$take(2).$pick(['moov', 'mdat', 'wide']),
            'wav' => 'RIFF'.$take(4).'WAVEfmt ',
            'webp' => 'RIFF'.$take(4).'WEBPVP8 ',
            'webm' => "\x1A\x45\xDF\xA3\x9F\x42\x86\x81\x01\x42\xF7\x81\x01\x42\xF2\x81\x04\x42\xF3\x81\x08\x42\x82\x84webm",
        };
        $tail = 1 + unpack('n', $take(2))[1] % 3000;

        return $head.$take($tail);
    };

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

    $id3 = fn (int $n): string => "ID3\x04\x00\x00".chr(($n >> 21) & 0x7F).chr(($n >> 14) & 0x7F).chr(($n >> 7) & 0x7F).chr($n & 0x7F);
    $ebmlId = "\x1A\x45\xDF\xA3";
    $at4 = fn (string $head, string $type, string $rest = "\0\0\0\0"): string => $head.$type.$rest.str_repeat("\0", 8);
    $sniffSamples = [];
    foreach (['isom', 'mp41', 'mp42', 'qt  ', 'qtxx', "qt\0\0", 'iso', 'isoX', "iso\0", 'is', 'heic', 'heix', 'heicX', 'mif1', 'mif1X', 'mif',
        'msf1', 'heim', 'heis', 'avic', 'hevc', 'avif', 'avifX', 'avis', 'avi', 'M4A ', 'M4A', 'M4AX', "M4A\0", 'M4B ', 'M4BX', 'M4P ',
        'M4V ', 'M4VH', 'F4A ', 'F4AX', 'F4B ', 'F4V ', 'F4VX', 'F4P ', 'MSNV', 'MSN', 'NDAS', 'NDSC', 'NDSH', 'NDSM', 'NDSP', 'NDSS',
        'NDXC', 'NDXH', 'NDXM', 'NDXP', 'NDXS', 'niko', 'XAVC', 'XAV', 'ARRI', 'avc1', 'avc', 'bbxm', 'dash', 'isml', 'mmp4', 'mobi',
        'mp4', 'mp21', 'mqt ', 'mqtx', '3gp4', 'KDDI', 'jp2 ', 'crx ', 'XXXX'] as $brand) {
        $sniffSamples[] = ["ftyp brand '{$brand}'", "\0\0\0\x18ftyp".$brand];
    }
    foreach ([
        'ftyp only' => "\0\0\0\x18ftyp",
        'ftyp size 0' => "\0\0\0\0ftypisom\0\0\0\0",
        'ftyp in text' => 'xxxxftypisom hello world',
        'moov 8 bytes' => "\0\0\0\x08moov",
        'mdat' => $box('mdat', str_repeat("\0", 8)),
        'wide 8 bytes' => "\0\0\0\x08wide",
        'wide then ftyp' => $box('wide', '').$ftyp('isom', []),
        'free' => $box('free', str_repeat("\0", 8)),
        'free then mdat' => $box('free', '').$box('mdat', ''),
        'skip then moov' => $box('skip', '').$box('moov', ''),
        'idsc' => $box('idsc', ''),
        'pckg' => $box('pckg', ''),
        'jpeg 4 bytes' => "\xFF\xD8\xFF\xE0",
        'jpeg ffd8ff00' => "\xFF\xD8\xFF\x00",
        'png 15 bytes' => "\x89PNG\r\n\x1a\n\0\0\0\x0DIHD",
        'png cgbi' => "\x89PNG\r\n\x1a\n\0\0\0\x04CgBI".str_repeat("\0", 8)."\0\0\0\x0DIHDR".str_repeat("\0", 13),
        'png cgbi without ihdr' => "\x89PNG\r\n\x1a\n\0\0\0\x04CgBI".str_repeat("\0", 30),
        'png other chunk' => "\x89PNG\r\n\x1a\n\0\0\0\x0DIHDX".str_repeat("\0", 20),
        'gif8 only' => 'GIF8',
        'gif9' => 'GIF9',
        'riff wave 12 bytes' => "RIFF\0\0\0\0WAVE",
        'riff webp 12 bytes' => "RIFF\0\0\0\0WEBP",
        'riff web' => "RIFF\0\0\0\0WEB",
        'riff wave in text' => 'RIFFxxxxWAVE',
        'riff webp in text' => 'RIFFxxxxWEBP',
        'riff unknown in text' => 'RIFFxxxxABCD',
        'riff unknown' => "RIFF\0\0\0\0ABCD",
        'riff avi' => "RIFF\0\0\0\0AVI LIST",
        'rifx wave' => "RIFX\0\0\0\0WAVE",
        'rf64' => "RF64\xFF\xFF\xFF\xFFWAVEds64",
        'webm DocType webmx' => $matroska('webmx'),
        'webm DocType WEBM' => $matroska('WEBM'),
        'ebml DocType right after' => $ebmlId."\x42\x82\x84webm",
        'ebml matroska right after' => $ebmlId."\x42\x82\x88matroska",
        'ebml DocType without size byte' => $ebmlId."\x42\x82webm",
        'ebml DocType two-byte size' => $ebmlId."\x42\x82\x40\x04webm",
        'ebml DocType size byte 0' => $ebmlId."\x42\x82\x00webm",
        'ebml first DocType decides' => $ebmlId."\x42\x82\x84abcd\x42\x82\x84webm",
        'ebml DocType id at 3' => "\x1A\x45\xDF\x42\x82\x84webm",
        'ebml DocType at 4100' => $ebmlId.str_repeat("\0", 4096)."\x42\x82\x84webm",
        'ebml DocType at 4101' => $ebmlId.str_repeat("\0", 4097)."\x42\x82\x84webm",
        'ebml DocType at 4100 cut short' => $ebmlId.str_repeat("\0", 4096)."\x42\x82\x84web",
        'ebml matroska at 4100' => $ebmlId.str_repeat("\0", 4096)."\x42\x82\x88matroska",
        'mp3 layer III v1 bitrate 0' => "\xFF\xFB\x00\x64".str_repeat("\0", 413),
        'mp3 layer III v1 bitrate 15' => "\xFF\xFB\xF0\x64".str_repeat("\0", 413),
        'mp3 layer III v1 no crc' => "\xFF\xFA\x90\x64".str_repeat("\0", 413),
        'mp3 layer III v1 32 kbps' => "\xFF\xFB\x10\x00".str_repeat("\0", 413),
        'mp3 layer III v1 3 bytes' => "\xFF\xFB\x90",
        'mp3 layer III v1 2 bytes' => "\xFF\xFB",
        'mp2 layer II v1' => "\xFF\xFD\x90\x00".str_repeat("\0", 413),
        'mp2 layer II v1 bitrate 0' => "\xFF\xFC\x00\x00".str_repeat("\0", 413),
        'mp2 layer II v1 2 bytes' => "\xFF\xFC",
        'mp3 layer III v2' => "\xFF\xF3\x90\x00".str_repeat("\0", 413),
        'mp3 layer III v2 2 bytes' => "\xFF\xF2",
        'mp2 layer II v2' => "\xFF\xF5\x90\x00".str_repeat("\0", 413),
        'mp1 layer I v2' => "\xFF\xF7\x90\x00".str_repeat("\0", 413),
        'mp3 layer III v2.5' => "\xFF\xE3\x90\x00".str_repeat("\0", 413),
        'mpeg layer I v1' => "\xFF\xFF\x90\x00".str_repeat("\0", 413),
        'mpeg v2.5 layer II' => "\xFF\xE5\x90\x00".str_repeat("\0", 413),
        'aac adts' => "\xFF\xF1\x50\x80".str_repeat("\0", 413),
        'jpeg then ftyp' => $at4("\xFF\xD8\xFF\xE0", 'ftyp', 'isom'),
        'gif then ftyp' => $at4('GIF8', 'ftyp', 'isom'),
        'mp3 frame then ftyp' => $at4("\xFF\xFB\x90\x64", 'ftyp', 'isom'),
        'mp3 frame then moov' => $at4("\xFF\xFB\x90\x64", 'moov'),
        'mp3 bitrate 0 then ftyp' => $at4("\xFF\xFB\x00\x00", 'ftyp', 'isom'),
        'mp2 frame then ftyp' => $at4("\xFF\xFC\x90\x00", 'ftyp', 'isom'),
        'mp2 frame then moov' => $at4("\xFF\xFC\x90\x00", 'moov'),
        'mp3 v2 frame then ftyp' => $at4("\xFF\xF2\x90\x00", 'ftyp', 'isom'),
        'aac adts then moov' => $at4("\xFF\xF1\x50\x80", 'moov'),
        'ebml with DocType then ftyp' => $ebmlId."ftypisom\x42\x82\x84webm",
        'ebml without DocType then ftyp' => $at4($ebmlId, 'ftyp', 'isom'),
        'ebml without DocType then moov' => $at4($ebmlId, 'moov'),
        'riff then ftyp' => $at4('RIFF', 'ftyp', 'isom'),
        'riff then moov' => $at4('RIFF', 'moov'),
        'riff then wide wave' => $at4('RIFF', 'wide', 'WAVE'),
        'riff then mdat webp' => $at4('RIFF', 'mdat', 'WEBP'),
        'riff webp then unknown brand' => 'RIFFftypWEBP',
        'riff then idsc wave' => 'RIFFidscWAVE'.substr($wav, 12),
        'riff then pckg wave' => 'RIFFpckgWAVE'.substr($wav, 12),
        'riff size jP wave' => "RIFFjP\x01\x00WAVE".substr($wav, 12),
        'id3 then ftyp' => $at4("ID3\x04", 'ftyp', 'isom'),
        'id3 then moov' => $at4("ID3\x04", 'moov'),
        'id3 alone' => 'ID3',
        'id3 4 bytes' => "ID3\x04",
        'id3 9 bytes' => "ID3\x04\0\0\0\0\0",
        'id3 then nothing' => $id3(0).str_repeat("\0", 40),
        'id3 then png' => $id3(0).$png,
        'id3 then jpeg' => $id3(0).$jpeg,
        'id3 then webm' => $id3(0).$ebmlId."\x42\x82\x84webm",
        'id3 then mp4' => $id3(0).$ftyp('isom', ['isom']),
        'id3 then wav' => $id3(0).$wav,
        'id3 then pdf' => $id3(0)."%PDF-1.4\n",
        'id3 then text' => $id3(0)."hello world\n",
        'id3 then html' => $id3(0).'<!DOCTYPE html><html><body>x</body></html>',
        'id3 then flac' => $id3(0)."fLaC\0\0\0\x22".str_repeat("\0", 40),
        'id3 then id3 then frame' => $id3(0).$id3(0).$mp3Frame,
        'id3 size bytes with high bits' => "ID3\x04\x00\x00\x80\x80\x80\x80".$mp3Frame,
        'id3 size 1 with high bit' => "ID3\x04\x00\x00\x00\x00\x00\x81\0".$mp3Frame,
        'id3 any version' => "ID3\xFF\xFF\xFF\x00\x00\x00\x00".$mp3Frame,
        'id3 tag past the end' => $id3(100)."\0\0",
        'one byte' => 'a',
        'one nul' => "\0",
        'two bytes text' => 'ab',
        'pdf header only' => '%PDF-',
        'pdf binary' => "%PDF-\0\0\0",
        'pdf after newline' => "\n%PDF-1.4\n",
        'pdf after newline binary' => "\n%PDF-\0\0",
        'pdf in text at 1024' => str_repeat(' ', 1024).'%PDF-',
        'pdf in text at 1025' => str_repeat(' ', 1025).'%PDF-',
        'pdf in binary at 100' => str_repeat("\0", 100)."%PDF-\0",
        'm3u binary' => "#EXTM3U\0\0\x01",
        'm3u lowercase' => "#extm3u\n",
        'html lowercase' => '<html><body>x</body></html>',
        'html head' => '<head><title>x</title></head>',
        'html doctype spaces' => "  \n<!doctype   html>",
        'html in the middle' => 'hello <html>',
        'html body only' => '<body>',
        'html h1 only' => '<h1>x</h1>',
        'html script' => '<script>x</script>',
        'html link' => '<a href="x">y</a>',
        'php upper case' => '<?PHP echo 1;',
        'php not at start' => "hello\n<?php echo 1;",
        'php binary' => "<?php\0\x01",
        'php short open tag' => "<?\necho 1;",
        'svg plain' => '<svg></svg>',
        'svg upper case' => '<SVG></SVG>',
        'xml then svg later' => "<?xml version=\"1.0\"?>\n<!-- c -->\n<svg xmlns=\"http://www.w3.org/2000/svg\"/>",
        'xml without svg' => "<?xml version=\"1.0\"?>\n<root/>",
        'utf-8 text' => "h\u{e9}llo w\u{f6}rld\n",
        'latin-1 text' => "h\xE9llo\n",
        'utf-16 with bom' => "\xFF\xFEh\0i\0",
        'utf-16 with bom and a control' => "\xFF\xFEh\0\x01\0",
        'text then nul' => "hello\0world",
        'text with del' => "hello\x7Fworld",
        'text with esc' => "hello\x1Bworld",
        'text with c1' => "hello\x81world",
        'text with so' => "hello\x0Eworld",
        'json' => '{"a":1}',
        'riff then 4 nuls' => "RIFF\0\0\0\0",
    ] as $name => $bytes) {
        $sniffSamples[] = [$name, $bytes];
    }

    // Rules for other formats that outrank a supported one for the same
    // bytes, so finfo refuses a file a weaker rule would call media.
    $tar = function (string $head, string $magic = "ustar\x0000", int $adjust = 0): string {
        $b = substr_replace(str_pad($head, 512, "\0"), $magic, 257, strlen($magic));
        $b = substr_replace($b, '        ', 148, 8);
        $b = substr_replace($b, sprintf("%06o\0 ", array_sum(array_map('ord', str_split($b))) + $adjust), 148, 8);

        return $b.str_repeat("\0", 512);
    };
    $sector = fn (string $head, int $at = 510, string $mark = "\x55\xAA"): string => substr_replace(str_pad($head, 1024, "\0"), $mark, $at, strlen($mark));
    $v2 = "\xFF\xF3\x90\x64";
    $put = fn (string $bytes, array $at, int $len = 64): string => array_reduce(array_keys($at),
        fn (string $b, int $off): string => substr_replace($b, $at[$off], $off, strlen($at[$off])), str_pad($bytes, $len, "\0"));
    $fat = fn (string $head, string $sectorSize, string $media, int $len = 64): string => $put($head, [11 => $sectorSize, 21 => $media], $len);
    foreach ([
        'tar header over png' => $tar($png),
        'tar header over jpeg' => $tar($jpeg),
        'tar header over mp4' => $tar($ftyp('isom', ['isom'])),
        'tar header over mp3' => $tar($mp3Frame),
        'tar header over wav' => $tar($wav),
        'old tar header over png' => $tar($png, "\0\0\0\0\0\0\0\0"),
        'tar checksum off by one over png' => $tar($png, "ustar\x0000", 1),
        'tar checksum with leading spaces over png' => (function () use ($png): string {
            $b = substr_replace(str_pad($png, 512, "\0"), '        ', 148, 8);
            $sum = array_sum(array_map('ord', str_split($b)));

            return substr_replace($b, sprintf('  %05o ', $sum), 148, 8).str_repeat("\0", 512);
        })(),
        'gpkg name, old tar header' => (function (): string {
            $b = str_pad("a/gpkg-1\0", 512, "\x01");
            $b = substr_replace($b, '        ', 148, 8);

            return substr_replace($b, sprintf("%06o\0 ", array_sum(array_map('ord', str_split($b)))), 148, 8).str_repeat("\0", 512);
        })(),
        'old tar header of other bytes' => (function (): string {
            $b = str_pad("a/gpkg-2\0", 512, "\x01");
            $b = substr_replace($b, '        ', 148, 8);

            return substr_replace($b, sprintf("%06o\0 ", array_sum(array_map('ord', str_split($b)))), 148, 8).str_repeat("\0", 512);
        })(),
        'tar header of 511 bytes over png' => substr($tar($png), 0, 511),
        'mbr signature in mp4' => $sector($ftyp('isom', ['isom'])),
        'mbr signature in mov' => $sector($box('moov', '')),
        'mbr signature in heic' => $sector($ftyp('heic', ['mif1'])),
        'mbr signature in m4a' => $sector($ftyp('M4A ', ['isom'])),
        'mbr signature in wav' => $sector($wav),
        'mbr signature in webp' => $sector($webp),
        'mbr signature in webm' => $sector($matroska('webm')),
        'mbr signature in mp3' => $sector($mp3Frame),
        'mbr signature in mp3 v2' => $sector($v2),
        'mbr signature in jpeg' => $sector($jpeg),
        'mbr signature in png' => $sector($png),
        'mbr signature in gif' => $sector('GIF89a'),
        'mbr signature in rf64' => $sector("RF64\xFF\xFF\xFF\xFFWAVEds64"),
        'mbr signature at 510 of an id3 file' => $sector($id3(0).$mp3Frame),
        'mbr signature at 510 after an id3 tag' => $id3(20).str_repeat("\0", 20).$sector($mp3Frame),
        'mbr signature cut at 511 bytes' => substr($sector($ftyp('isom', ['isom'])), 0, 511),
        'mbr signature at 509' => $sector($ftyp('isom', ['isom']), 509),
        'fat boot sector in mp3' => $fat($mp3Frame, "\x00\x01", "\xF0"),
        'fat boot sector in mp3 v2' => $fat($v2, "\x00\x02", "\xF8"),
        'fat boot sector in mp2' => $fat("\xFF\xFD\x90\x00", "\x00\x80", "\xFF"),
        'fat boot sector after an id3 tag' => $id3(0).$fat($mp3Frame, "\x00\x02", "\xF0"),
        'fat sector size 32768' => $fat($mp3Frame, "\x00\x80", "\xF0"),
        'fat sector size 33024' => $fat($mp3Frame, "\x00\x81", "\xF0"),
        'fat sector size 16' => $fat($mp3Frame, "\x10\x00", "\xF0"),
        'fat sector size 528' => $fat($mp3Frame, "\x10\x02", "\xF0"),
        'fat media descriptor e0' => $fat($mp3Frame, "\x00\x02", "\xE0"),
        'fat frame with bit 6 of byte 2' => $fat("\xFF\xFB\xD0\x64", "\x00\x02", "\xF0"),
        'fat frame with bit 7 of byte 3' => $fat("\xFF\xFB\x90\xC4", "\x00\x02", "\xF0"),
        'fat 22 bytes' => $fat($mp3Frame, "\x00\x01", "\xF0", 22),
        'fat 22 bytes that print nothing' => $fat("\xFF\xFB\x90\x00", "\x00\x02", "\xF0", 22),
        'fat 24 bytes with sectors per fat' => $put($fat("\xFF\xFB\x90\x00", "\x00\x02", "\xF0", 24), [22 => "\x01\x00"], 24),
        'fat 26 bytes' => $fat("\xFF\xFB\x90\x00", "\x00\x02", "\xF0", 26),
        'fat 21 bytes' => substr($fat($mp3Frame, "\x00\x01", "\xF0"), 0, 21),
        'tiff little-endian then moov' => $at4("II\x2A\x00", 'moov'),
        'tiff big-endian then ftyp' => $at4("MM\x00\x2A", 'ftyp', 'isom'),
        'photoshop then wide' => $put('8BPSwide', [18 => "\0\0\0\x01"]),
        'photoshop with no width then wide' => $put('8BPSwide', []),
        'pcx then ftyp' => $put("\x0A\x00\x00\x18ftypisom", []),
        'pcx version 1 then ftyp' => $put("\x0A\x01\x00\x18ftypisom", []),
        'pcx depth 0 then ftyp' => $put("\x0A\x00\x00\x00ftypisom", []),
        'pcx zero long at 8 then mdat' => $put("\x0A\x00\x00\x18mdat", []),
        'box size 0x1b3 then moov' => $put("\0\0\x01\xB3moov", []),
        'box size 0x1ba then ftyp' => $put("\0\0\x01\xBAftypisom", []),
        'box size 0x1bb then mdat' => $put("\0\0\x01\xBBmdat", []),
        'box size 0x1b0 then wide' => $put("\0\0\x01\xB0wide", []),
        'box size 0x1b5 then ftyp' => $put("\0\0\x01\xB5ftypM4A ", []),
        'box size 0x167 then moov' => $put("\0\0\x01\x67moov", []),
        'box size 0x1b1 then moov' => $put("\0\0\x01\xB1moov", []),
        'box size 0x100 then ftyp' => $put("\0\0\x01\x00ftypisom", []),
        'box size 0x100 then ftyp with reserved bytes' => $put("\0\0\x01\x00ftypisom", [16 => "\x01"]),
        'box size 0x100 then moov with an icon directory' => $put("\0\0\x01\x00moov", [16 => "\x01", 18 => "\x16\0\0\0"]),
        'box size 0x100 then moov with an icon directory past the end' => $put("\0\0\x01\x00moov", [16 => "\x01", 18 => "\x46\0\0\0"]),
        'box size 0x200 then mdat with an icon directory' => $put("\0\0\x02\x00mdat", [9 => "\xFF", 18 => "\x0E\0\0\0"]),
        'box size 0x200 then mdat' => $put("\0\0\x02\x00mdat", [9 => "\x01", 18 => "\x0E\0\0\0"]),
        'box size 0xffff then ftyp' => $put("\0\0\xFF\xFFftypisom", []),
        'box size 0x1a00 then moov with byte 20 at 5' => $put("\0\0\x1A\x00moov", [20 => "\x05"]),
        'box size 0x1a00 then moov' => $put("\0\0\x1A\x00moov", [20 => "\x20"]),
        'box size 0x83400 then moov' => $put("\0\x08\x34\x00moov", []),
        'box size 0x80000 then moov' => $put("\0\x08\x00\x00moov", []),
        'box size 0x8fca then moov' => $put("\0\0\x8F\xCAmoov", []),
        'box size 0x1c0000 then mdat' => $put("\0\x1C\0\0mdat", [], 600),
        'box size 0x40000 then mdat' => $put("\0\x04\0\0mdat", [], 600),
        'box size 0x40000 then mdat with a quad at 492' => $put("\0\x04\0\0mdat", [496 => "\x01"], 600),
        'box size 0x40000 then mdat with version at 1028' => $put("\0\x04\0\0mdat", [1028 => 'version'], 1100),
        'box size 0x40000 then mdat of 499 bytes' => $put("\0\x04\0\0mdat", [], 499),
        'tex font metric in mp3 v2' => $put("\xFF\xF3\x00\x11", [], 417),
        'tex font metric in mp2' => $put("\xFF\xFD\x00\x12", [], 417),
        'arj in mp3 v2.5' => $put("\xFF\xE3\x60\xEA", [4 => 'x'], 417),
        'bs image in mp3 v2' => $put("\xFF\xF3\x00\x38", [4 => 'x'], 417),
        'netbsd core in mp3 v2' => $put("\xFF\xF3\x8F\xCA", [4 => 'x'], 417),
        'netbsd core in mp3' => $put("\xFF\xFB\x8F\xCA", [4 => 'x'], 417),
        'v8 bytecode in mp3 v2' => $put("\xFF\xF3\xDE\xC0", [4 => 'x', 32 => "\x01\x00\x00\x80"], 417),
        'v8 bytecode of the oldest layout in mp3 v2' => $put("\xFF\xF3\xDE\xC0", [4 => 'x', 32 => "\x01", 40 => "\x01\x00\x00\x80"], 417),
        'v8 bytecode in mp3 v2 with zeros' => $put("\xFF\xF3\xDE\xC0", [4 => 'x', 32 => "\x00\x00\x00\x00"], 417),
        'v8 bytecode in mp3 v2 failing' => $put("\xFF\xF3\xDE\xC0", [4 => 'x', 32 => "\x01\x00\x00\x00", 40 => "\x01"], 417),
        'yac in mp3 v2' => $put($v2, [14 => 'YC', 4 => 'x'], 417),
        'old dump in mp3 v2' => $put($v2, [18 => "\x6B\xEA", 4 => 'x'], 417),
        'com at 2 in mp3 v2' => $put("\xFF\xF3\xCD\x21", [4 => 'x'], 417),
        'com at 4 in mp3 v2' => $put($v2, [4 => "\xCD\x21"], 417),
        'com at 5 in mp2' => $put("\xFF\xFD\x90\x00", [5 => "\xCD\x21"], 417),
        'com at 7 in mp3 v2' => $put($v2, [7 => "\xCD\x21", 4 => 'x'], 417),
        'com at 10 in mp3 v2' => $put($v2, [10 => "\xCD\x21", 4 => 'x'], 417),
        'com at 10 and 5 in mp3 v2' => $put($v2, [10 => "\xCD\x21", 5 => "\xCD\x21"], 417),
        'com at 13 in mp3 v2' => $put($v2, [13 => "\xCD\x21", 4 => 'x'], 417),
        'com at 18 after 7e in mp3 v2' => $put($v2, [17 => "\x7E\xCD\x21", 4 => 'x'], 417),
        'com at 18 after 7d in mp3 v2' => $put($v2, [17 => "\x7D\xCD\x21", 4 => 'x'], 417),
        'com at 18 after 80 in mp3 v2' => $put($v2, [17 => "\x80\xCD\x21", 4 => 'x'], 417),
        'com at 23 in mp3 v2.5' => $put("\xFF\xE3\x90\x64", [23 => "\xCD\x21"], 417),
        'com at 30 in mp3 v2' => $put($v2, [30 => "\xCD\x21"], 417),
        'com at 70 in mp3 v2' => $put($v2, [70 => "\xCD\x21"], 417),
        'com at 7 in mp3 with a bad bitrate' => $put("\xFF\xFB\x00\x64", [7 => "\xCD\x21"], 417),
        'com at 7 in mp3' => $put($mp3Frame, [7 => "\xCD\x21"], 417),
        'unicos in mp3 v2' => $put($v2, [6 => "\x01\x07"], 417),
        'qdos in mp3 v2' => $put($v2, [6 => "\x4A\xFB"], 417),
        'geoswath in mp3 v2' => $put($v2, [4 => "\x20\x02\x01\x00"], 417),
        'geoswath with no ping header in mp3 v2' => $put($v2, [4 => "\x20\x02\x00\x80"], 417),
        'aix core in mp3 v2' => $put($v2, [4 => "\x0F\xEE\xDD\xB0"], 417),
        'aix core of both widths in mp3 v2' => $put($v2, [4 => "\x0F\xEE\xDD\xB3"], 417),
        'grub in mp3 v2' => $put($v2, [0x200 => "\xEA\x70", 0x206 => "\x03\x02", 0x212 => '**'], 1024),
        'grub version 3.0 in mp3 v2' => $put($v2, [0x200 => "\xEA\x70", 0x206 => "\x03\x00", 0x212 => '**'], 1024),
        'sun disk label in mp3 v2' => $put($v2, [0770 => "\x01\0\0\0\xDA\xBE"], 1024),
        'sun disk label with no blocks in mp3 v2' => $put($v2, [0774 => "\xDA\xBE"], 1024),
        'mfs in mp3 v2' => $put($v2, [0x400 => "\xD2\xD7"], 2048),
        'hfs+ in mp3 v2' => $put($v2, [0x400 => 'H+'], 2048),
        'hfsx in mp2' => $put("\xFF\xFD\x90\x00", [0x400 => 'HX'], 2048),
        'hfs+ in mp3' => $put($mp3Frame, [0x400 => 'H+'], 2048),
        'ext2 in mp3 v2' => $put($v2, [0x438 => "\x53\xEF"], 2048),
        'hfs+ after an id3 tag' => $id3(0).$put($v2, [0x400 => 'H+'], 2048),
    ] as $name => $bytes) {
        $sniffSamples[] = [$name, $bytes];
    }
    $sniff = [];
    $probePath = "{$dir}/sniff";
    foreach ($sniffSamples as [$name, $bytes]) {
        file_put_contents($probePath, $bytes);
        $sniff[] = ['name' => $name, 'bytes' => ['b64' => base64_encode($bytes)], 'finfo' => (new finfo(FILEINFO_MIME_TYPE))->file($probePath)];
    }

    $id3Reach = [];
    $limit = 7 * 1024 * 1024;
    foreach ([100 * 1024, $limit - 13, $limit - 12] as $tagSize) {
        file_put_contents($probePath, $id3($tagSize).str_repeat("\0", $tagSize).$mp3Frame);
        $id3Reach[] = ['tag_size' => $tagSize, 'finfo' => (new finfo(FILEINFO_MIME_TYPE))->file($probePath)];
    }
    $id3Nesting = [];
    foreach ([49, 50] as $n) {
        file_put_contents($probePath, str_repeat($id3(0), $n).$mp3Frame);
        $row = ['n' => $n];
        foreach (['finfo' => fn () => (new finfo(FILEINFO_MIME_TYPE))->file($probePath),
            'get_mime_type' => fn () => (new UploadedFile($probePath, 'n.mp3', 'audio/mpeg', UPLOAD_ERR_OK, true))->getMimeType()] as $key => $detect) {
            try {
                $row[$key] = $detect();
            } catch (Throwable $e) {
                $row[$key] = ['class' => get_class($e), 'message' => $e->getMessage()];
            }
        }
        $id3Nesting[] = $row;
    }

    // Realistic files: each kind's header, then 1 to 3000 bytes that stand
    // for compressed data, from a SHA-256 counter stream Go repeats
    // (go/internal/media/sniff_test.go realisticFile).
    $realistic = [];
    $perKind = 2000;
    foreach (['mp3v1', 'mp3v2', 'mpeg', 'id3mp3', 'jpeg', 'png', 'gif', 'mp4', 'mov', 'wav', 'webp', 'webm'] as $kind) {
        $digest = hash_init('sha256');
        $answers = [];
        for ($i = 0; $i < $perKind; $i++) {
            $bytes = $realisticFile($kind, $i);
            hash_update($digest, pack('N', strlen($bytes)).$bytes);
            file_put_contents($probePath, $bytes);
            $answers[] = (new finfo(FILEINFO_MIME_TYPE))->file($probePath);
        }
        $counts = array_count_values($answers);
        arsort($counts);
        $usual = array_key_first($counts);
        $others = [];
        foreach ($answers as $i => $answer) {
            if ($answer !== $usual) {
                $others[] = [$i, $answer];
            }
        }
        $realistic[] = ['kind' => $kind, 'count' => $perKind, 'sha256' => hash_final($digest), 'finfo' => $usual, 'others' => $others];
    }
    unlink($probePath);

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
        'sniff' => $sniff,
        'id3_reach' => $id3Reach,
        'id3_nesting' => $id3Nesting,
        'realistic' => $realistic,
    ];
});
