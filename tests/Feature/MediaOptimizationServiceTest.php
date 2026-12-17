<?php

use App\Enums\MimeType;
use App\Models\Media;
use App\Services\MediaOptimizationService;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Storage;
use Symfony\Component\Process\Exception\ProcessFailedException;
use Symfony\Component\Process\Exception\ProcessSignaledException;
use Symfony\Component\Process\ExecutableFinder;
use Symfony\Component\Process\Process;

/**
 * Write a test fixture with FFmpeg: $args are its inputs and output options.
 *
 * @param  list<string>  $args
 */
function makeVideo(string $ffmpeg, string $path, array $args): void
{
    (new Process([$ffmpeg, '-v', 'error', '-y', ...$args, $path]))->mustRun();
}

/**
 * FFmpeg's test pattern as an input, cut to $seconds by an output -t.
 *
 * @return list<string>
 */
function testSourceInput(string $size, int $seconds = 1): array
{
    return ['-f', 'lavfi', '-i', "testsrc=size={$size}:rate=5", '-t', (string) $seconds];
}

/**
 * Every stream and the container of a file, as ffprobe reports them.
 *
 * @return array{streams: list<array<string, mixed>>, format: array<string, mixed>}
 */
function probeVideoFile(string $ffprobe, string $path): array
{
    $process = new Process([$ffprobe, '-v', 'error', '-show_streams', '-show_format', '-of', 'json', $path]);
    $process->mustRun();

    return json_decode($process->getOutput(), true);
}

/**
 * The streams of one type in a probe, in file order.
 *
 * @param  array{streams: list<array<string, mixed>>}  $probe
 * @return list<array<string, mixed>>
 */
function streamsOfType(array $probe, string $type): array
{
    return array_values(array_filter($probe['streams'], fn (array $stream): bool => $stream['codec_type'] === $type));
}

/**
 * The display matrix rotation of a stream, or null when it has none.
 *
 * @param  array<string, mixed>  $stream
 */
function displayRotation(array $stream): ?float
{
    foreach ($stream['side_data_list'] ?? [] as $sideData) {
        if (($sideData['side_data_type'] ?? null) === 'Display Matrix') {
            return (float) $sideData['rotation'];
        }
    }

    return null;
}

/**
 * Copy $source to $path with a quarter turn in the container, the way phones
 * store a portrait video. -display_rotation needs FFmpeg 6; older builds take
 * the stream's rotate tag instead. Returns the rotation ffprobe then reports.
 */
function rotateVideo(string $ffmpeg, string $ffprobe, string $source, string $path): ?float
{
    $attempts = [
        ['-display_rotation', '-90', '-i', $source, '-c', 'copy', '-f', 'mov'],
        ['-i', $source, '-c', 'copy', '-metadata:s:v:0', 'rotate=90', '-f', 'mov'],
    ];

    foreach ($attempts as $args) {
        if ((new Process([$ffmpeg, '-v', 'error', '-y', ...$args, $path]))->run() !== 0) {
            continue;
        }

        $rotation = displayRotation(streamsOfType(probeVideoFile($ffprobe, $path), 'video')[0]);

        if ($rotation !== null) {
            return $rotation;
        }
    }

    return null;
}

/**
 * Rename a QuickTime file's first AAC track to 'apac', the spatial audio
 * codec iPhones write and FFmpeg cannot decode, and hide its decoder
 * configuration so FFmpeg cannot read it as AAC either.
 */
function markFirstAudioTrackAsApac(string $path): void
{
    $bytes = file_get_contents($path);
    $sampleEntry = strpos($bytes, 'mp4a');
    $bytes = substr_replace($bytes, 'apac', $sampleEntry, 4);
    $bytes = substr_replace($bytes, 'xxxx', strpos($bytes, 'esds', $sampleEntry), 4);
    file_put_contents($path, $bytes);
}

/**
 * Whether a command-line tool is there and starts: a Homebrew libheif whose
 * shared libraries are missing is on the PATH but dies at load.
 */
function toolRuns(?string $path, string $argument): bool
{
    if ($path === null) {
        return false;
    }

    try {
        return (new Process([$path, $argument]))->run() === 0;
    } catch (ProcessSignaledException) {
        return false;
    }
}

/**
 * Read a big-endian unsigned integer of 2 or 4 bytes.
 */
function readBigEndian(string $bytes, int $offset, int $width): int
{
    return unpack($width === 2 ? 'n' : 'N', $bytes, $offset)[1];
}

/**
 * The ISO BMFF boxes directly inside $bytes between $start and $end, in order:
 * each box's type, and the offsets of its contents and of its end.
 *
 * @return array<int, array{type: string, body: int, end: int}>
 */
function isoBoxes(string $bytes, int $start, int $end): array
{
    $boxes = [];

    for ($offset = $start; $offset + 8 <= $end; $offset = $boxEnd) {
        $size = readBigEndian($bytes, $offset, 4);
        $body = $offset + 8;

        if ($size === 1) {
            $size = unpack('J', $bytes, $body)[1];
            $body += 8;
        } elseif ($size === 0) {
            $size = $end - $offset;
        }

        $boxEnd = $offset + $size;

        if ($boxEnd < $body || $boxEnd > $end) {
            throw new RuntimeException('Malformed box at offset '.$offset);
        }

        $boxes[] = ['type' => substr($bytes, $offset + 4, 4), 'body' => $body, 'end' => $boxEnd];
    }

    return $boxes;
}

/**
 * The child boxes of a HEIF file's meta box, by type. Each type appears once.
 *
 * @return array<string, array{type: string, body: int, end: int}>
 */
function heifMetaBoxes(string $bytes): array
{
    $meta = collect(isoBoxes($bytes, 0, strlen($bytes)))->firstWhere('type', 'meta');

    return collect(isoBoxes($bytes, $meta['body'] + 4, $meta['end']))->keyBy('type')->all();
}

/**
 * Where a HEIF file names its primary image (the offset and width of the
 * item id in its pitm box) and the ids of its top level images: image items
 * that are not a thumbnail, an auxiliary image (alpha, depth) or a grid tile.
 *
 * @return array{offset: int, width: int, primary: int, images: list<int>}
 */
function heifImages(string $bytes): array
{
    $boxes = heifMetaBoxes($bytes);

    $pitm = $boxes['pitm'];
    $width = ord($bytes[$pitm['body']]) === 0 ? 2 : 4;
    $offset = $pitm['body'] + 4;

    $iinf = $boxes['iinf'];
    $countWidth = ord($bytes[$iinf['body']]) === 0 ? 2 : 4;
    $types = [];

    foreach (isoBoxes($bytes, $iinf['body'] + 4 + $countWidth, $iinf['end']) as $infe) {
        $version = ord($bytes[$infe['body']]);

        if ($infe['type'] !== 'infe' || $version < 2) {
            throw new RuntimeException('Unexpected item info entry: '.$infe['type'].' version '.$version);
        }

        $idWidth = $version === 2 ? 2 : 4;
        $id = readBigEndian($bytes, $infe['body'] + 4, $idWidth);
        $types[$id] = substr($bytes, $infe['body'] + 4 + $idWidth + 2, 4);
    }

    $notTopLevel = [];

    if (isset($boxes['iref'])) {
        $iref = $boxes['iref'];
        $idWidth = ord($bytes[$iref['body']]) === 0 ? 2 : 4;

        foreach (isoBoxes($bytes, $iref['body'] + 4, $iref['end']) as $reference) {
            $from = readBigEndian($bytes, $reference['body'], $idWidth);
            $count = readBigEndian($bytes, $reference['body'] + $idWidth, 2);
            $to = [];

            for ($index = 0; $index < $count; $index++) {
                $to[] = readBigEndian($bytes, $reference['body'] + $idWidth + 2 + $index * $idWidth, $idWidth);
            }

            $notTopLevel = [...$notTopLevel, ...match ($reference['type']) {
                'thmb', 'auxl' => [$from],
                'dimg' => $to,
                default => [],
            }];
        }
    }

    $imageTypes = ['hvc1', 'av01', 'avc1', 'vvc1', 'jpeg', 'j2k1', 'unci', 'grid', 'iden', 'iovl'];
    $images = array_keys(array_filter($types, fn (string $type): bool => in_array($type, $imageTypes, true)));

    return [
        'offset' => $offset,
        'width' => $width,
        'primary' => readBigEndian($bytes, $offset, $width),
        'images' => array_values(array_diff($images, $notTopLevel)),
    ];
}

/**
 * Write a 64x48 PNG of one colour, with no alpha channel (heif-enc would
 * store alpha as an extra image).
 */
function makeSolidPng(string $path, string $colour): void
{
    $image = new Imagick;
    $image->newImage(64, 48, new ImagickPixel($colour));
    $image->writeImage('PNG24:'.$path);
    $image->destroy();
}

/**
 * The red, green and blue of a JPEG's centre pixel, 0 to 255.
 *
 * @return array{r: int, g: int, b: int}
 */
function centrePixel(string $path): array
{
    $image = new Imagick($path);
    $colour = $image->getImagePixelColor(intdiv($image->getImageWidth(), 2), intdiv($image->getImageHeight(), 2))->getColor();
    $image->destroy();

    return ['r' => $colour['r'], 'g' => $colour['g'], 'b' => $colour['b']];
}

describe('MediaOptimizationService', function () {
    describe('needsOptimization', function () {
        it('returns true for HEIC images', function () {
            $media = Media::factory()->heic()->make();
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeTrue();
        });

        it('returns true for HEIF images', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::HEIF->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeTrue();
        });

        it('returns true for AVIF images', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::AVIF->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeTrue();
        });

        it('returns true for MOV videos', function () {
            $media = Media::factory()->mov()->make();
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeTrue();
        });

        it('returns true for WebM videos', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::WEBM_VIDEO->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeTrue();
        });

        it('returns false for JPEG images', function () {
            $media = Media::factory()->image()->make();
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeFalse();
        });

        it('returns false for PNG images', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::PNG->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeFalse();
        });

        it('returns false for MP4 videos', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::MP4->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeFalse();
        });

        it('returns false for audio files', function () {
            $media = Media::factory()->audio()->make();
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeFalse();
        });

        it('returns false for GIF images', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::GIF->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeFalse();
        });

        it('returns false for WebP images', function () {
            $media = Media::factory()->make(['mime_type' => MimeType::WEBP->value]);
            $service = new MediaOptimizationService;

            expect($service->needsOptimization($media))->toBeFalse();
        });
    });

    describe('needsImageConversion', function () {
        it('returns true only for HEIC, HEIF, and AVIF', function () {
            $service = new MediaOptimizationService;

            $convertible = [MimeType::HEIC, MimeType::HEIF, MimeType::AVIF];

            foreach ($convertible as $mime) {
                $media = Media::factory()->make(['mime_type' => $mime->value]);
                expect($service->needsImageConversion($media))->toBeTrue(
                    "Expected {$mime->value} to need image conversion"
                );
            }
        });
    });

    describe('needsVideoOptimization', function () {
        it('returns true only for MOV and WebM video', function () {
            $service = new MediaOptimizationService;

            $optimizable = [MimeType::MOV, MimeType::WEBM_VIDEO];

            foreach ($optimizable as $mime) {
                $media = Media::factory()->make(['mime_type' => $mime->value]);
                expect($service->needsVideoOptimization($media))->toBeTrue(
                    "Expected {$mime->value} to need video optimization"
                );
            }
        });

        it('returns false for MP4', function () {
            $service = new MediaOptimizationService;
            $media = Media::factory()->make(['mime_type' => MimeType::MP4->value]);

            expect($service->needsVideoOptimization($media))->toBeFalse();
        });
    });

    describe('decoders a file cannot choose', function () {
        beforeEach(function () {
            Storage::fake('local');
            Storage::disk('local')->makeDirectory('uploads/2026/03');
        });

        describe('with FFmpeg', function () {
            beforeEach(function () {
                $finder = new ExecutableFinder;
                $this->ffmpeg = $finder->find('ffmpeg');
                requireTool($this->ffmpeg !== null && $finder->find('ffprobe') !== null, 'ffmpeg and ffprobe');
            });

            it('refuses a QuickTime upload that is an FFmpeg concat list pointing at another video', function () {
                $disk = Storage::disk('local');
                makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/victim.mp4'), [...testSourceInput('64x48'), '-pix_fmt', 'yuv420p']);
                $disk->put('uploads/2026/03/attacker.mov', "ffconcat version 1.0\nfile victim.mp4\n");
                $media = Media::factory()->mov()->create(['filename' => 'attacker', 'path' => 'uploads/2026/03/attacker.mov']);

                expect(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(ProcessFailedException::class)
                    ->and($disk->exists('uploads/2026/03/attacker.mp4'))->toBeFalse()
                    ->and($media->fresh()->path)->toBe('uploads/2026/03/attacker.mov');
            });

            it('still converts a real QuickTime video', function () {
                $disk = Storage::disk('local');
                makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/clip.mov'), [...testSourceInput('64x48'), '-pix_fmt', 'yuv420p']);
                $media = Media::factory()->mov()->create(['filename' => 'clip', 'path' => 'uploads/2026/03/clip.mov']);

                (new MediaOptimizationService)->optimizeVideo($media);

                $media->refresh();
                expect($media->path)->toBe('uploads/2026/03/clip.mp4')
                    ->and($media->mime_type)->toBe('video/mp4')
                    ->and($media->metadata)->toMatchArray(['width' => 64, 'height' => 48])
                    ->and($disk->exists('uploads/2026/03/clip.mov'))->toBeFalse();
            });
        });

        it('refuses a HEIC upload that is really an SVG', function () {
            requireTool(extension_loaded('imagick'), 'the imagick extension');

            $disk = Storage::disk('local');
            $disk->put('uploads/2026/03/drawing.heic', '<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4"><rect width="4" height="4" fill="red"/></svg>');
            $media = Media::factory()->heic()->create(['filename' => 'drawing', 'path' => 'uploads/2026/03/drawing.heic']);

            expect(fn () => (new MediaOptimizationService)->convertImage($media))->toThrow(ImagickException::class)
                ->and($disk->exists('uploads/2026/03/drawing.jpg'))->toBeFalse();
        });
    });

    describe('converting images', function () {
        beforeEach(function () {
            Storage::fake('local');
            Storage::disk('local')->makeDirectory('uploads/2026/03');

            $finder = new ExecutableFinder;
            $this->heifEnc = $finder->find('heif-enc');
            $this->heifInfo = $finder->find('heif-info');
            requireTool(
                extension_loaded('imagick') && Imagick::queryFormats('HEIC') !== []
                    && toolRuns($this->heifEnc, '--version') && toolRuns($this->heifInfo, '--version'),
                'Imagick with HEIC, heif-enc and heif-info',
            );
        });

        it('converts the primary image of a HEIC holding several', function (bool $primarySecond, string $colour) {
            $disk = Storage::disk('local');
            makeSolidPng($disk->path('red.png'), 'red');
            makeSolidPng($disk->path('blue.png'), 'blue');
            $heic = $disk->path('uploads/2026/03/multi.heic');
            (new Process([$this->heifEnc, '-q', '50', '-o', $heic, $disk->path('red.png'), $disk->path('blue.png')]))->mustRun();

            $bytes = file_get_contents($heic);
            $images = heifImages($bytes);
            expect($images['images'])->toHaveCount(2)->toContain($images['primary']);

            if ($primarySecond) {
                $second = array_values(array_diff($images['images'], [$images['primary']]))[0];
                $bytes = substr_replace($bytes, pack($images['width'] === 2 ? 'n' : 'N', $second), $images['offset'], $images['width']);
                file_put_contents($heic, $bytes);

                $info = (new Process([$this->heifInfo, $heic]))->mustRun()->getOutput();
                expect(heifImages($bytes)['primary'])->toBe($second)
                    ->and($info)->toMatch('/\(id='.$second.'\), primary\b/');
            }

            $media = Media::factory()->heic()->create(['filename' => 'multi', 'path' => 'uploads/2026/03/multi.heic']);

            (new MediaOptimizationService)->convertImage($media);

            $pixel = centrePixel($disk->path('uploads/2026/03/multi.jpg'));
            $main = $colour === 'red' ? 'r' : 'b';
            $other = $colour === 'red' ? 'b' : 'r';
            expect($media->fresh()->path)->toBe('uploads/2026/03/multi.jpg')
                ->and($pixel[$main])->toBeGreaterThan(200)
                ->and($pixel[$other])->toBeLessThan(55)
                ->and($pixel['g'])->toBeLessThan(55);
        })->with([
            'primary first' => [false, 'red'],
            'primary second' => [true, 'blue'],
        ]);
    });

    describe('converting videos', function () {
        beforeEach(function () {
            Storage::fake('local');
            Storage::disk('local')->makeDirectory('uploads/2026/03');

            $finder = new ExecutableFinder;
            $this->ffmpeg = $finder->find('ffmpeg');
            $this->ffprobe = $finder->find('ffprobe');
            requireTool($this->ffmpeg !== null && $this->ffprobe !== null, 'ffmpeg and ffprobe');

            config([
                'klog.media_optimization.ffmpeg_path' => $this->ffmpeg,
                'klog.media_optimization.ffprobe_path' => $this->ffprobe,
            ]);
        });

        it('strips location and other metadata from the converted video', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/tagged.mov'), [
                '-f', 'lavfi', '-i', 'testsrc=size=64x48:rate=5', '-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000',
                '-t', '1', '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-c:a', 'aac',
                '-metadata', 'location=+12.3456-065.4321/', '-metadata', 'creation_time=2026-01-02T03:04:05Z', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'tagged', 'path' => 'uploads/2026/03/tagged.mov']);

            expect(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/tagged.mov'))['format']['tags'])
                ->toHaveKeys(['location', 'creation_time']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $tags = array_keys(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/tagged.mp4'))['format']['tags'] ?? []);
            expect(array_diff($tags, ['major_brand', 'minor_version', 'compatible_brands', 'encoder']))->toBe([]);
        });

        it('fits a rotated video into the size limit by its displayed size', function () {
            $disk = Storage::disk('local');
            $stored = $disk->path('uploads/2026/03/stored.mov');
            makeVideo($this->ffmpeg, $stored, [...testSourceInput('1440x810'), '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-f', 'mov']);
            $rotation = rotateVideo($this->ffmpeg, $this->ffprobe, $stored, $disk->path('uploads/2026/03/portrait.mov'));

            $version = strtok((new Process([$this->ffmpeg, '-version']))->mustRun()->getOutput(), "\n");
            expect($rotation === null ? null : abs($rotation))->toBe(90.0, "{$version} wrote no quarter turn into the fixture");

            $media = Media::factory()->mov()->create(['filename' => 'portrait', 'path' => 'uploads/2026/03/portrait.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $video = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/portrait.mp4')), 'video')[0];
            expect([$video['width'], $video['height']])->toBe([608, 1080])
                ->and(displayRotation($video) ?? 0.0)->toEqual(0.0)
                ->and($media->fresh()->metadata)->toMatchArray(['width' => 608, 'height' => 1080]);
        });

        it('converts an anamorphic video to square pixels at its displayed size', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/anamorphic.mov'), [
                ...testSourceInput('720x480'), '-vf', 'setsar=32/27', '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'anamorphic', 'path' => 'uploads/2026/03/anamorphic.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $video = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/anamorphic.mp4')), 'video')[0];
            expect([$video['width'], $video['height']])->toBe([852, 480])
                ->and($video['sample_aspect_ratio'] ?? '1:1')->toBe('1:1');
        });

        it('converts an odd sized video to the nearest even size', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/odd.webm'), [
                ...testSourceInput('65x49'), '-pix_fmt', 'yuv420p', '-c:v', 'libvpx-vp9', '-deadline', 'realtime', '-cpu-used', '8', '-f', 'webm',
            ]);
            $media = Media::factory()->mov()->create(['mime_type' => MimeType::WEBM_VIDEO->value, 'filename' => 'odd', 'path' => 'uploads/2026/03/odd.webm']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $video = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/odd.mp4')), 'video')[0];
            expect([$video['width'], $video['height']])->toBe([64, 48])
                ->and($video['codec_name'])->toBe('h264');
        });

        it('converts 4:4:4 video to 4:2:0', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/full-chroma.webm'), [
                ...testSourceInput('64x48'), '-pix_fmt', 'yuv444p', '-c:v', 'libvpx-vp9', '-deadline', 'realtime', '-cpu-used', '8', '-f', 'webm',
            ]);
            $media = Media::factory()->mov()->create(['mime_type' => MimeType::WEBM_VIDEO->value, 'filename' => 'full-chroma', 'path' => 'uploads/2026/03/full-chroma.webm']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $video = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/full-chroma.mp4')), 'video')[0];
            expect($video['pix_fmt'])->toBe('yuv420p')
                ->and($video['profile'])->not->toBe('High 4:4:4 Predictive');
        });

        it('converts full range video to limited range yuv420p', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/full-range.mov'), [
                ...testSourceInput('64x48'), '-pix_fmt', 'yuvj422p', '-c:v', 'mjpeg', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'full-range', 'path' => 'uploads/2026/03/full-range.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $video = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/full-range.mp4')), 'video')[0];
            expect($video['pix_fmt'])->toBe('yuv420p')
                ->and($video['color_range'] ?? null)->toBe('tv');
        });

        it('converts 10 bit HDR video to 8 bit and tone maps it where zscale exists', function () {
            if (getenv('CI')) {
                expect(MediaOptimizationService::hasZscale())->toBeTrue('production\'s FFmpeg has zscale, so CI must too');
            }

            // Below the fixture's size, so the scale that runs before the tone mapping really resizes.
            config(['klog.media_optimization.video_max_dimension' => 32]);

            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/hdr.mov'), [
                ...testSourceInput('64x48'), '-vf', 'format=yuv420p10le', '-c:v', 'libx265',
                '-x265-params', 'log-level=error:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc',
                '-color_primaries', 'bt2020', '-color_trc', 'arib-std-b67', '-colorspace', 'bt2020nc', '-tag:v', 'hvc1', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'hdr', 'path' => 'uploads/2026/03/hdr.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $video = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/hdr.mp4')), 'video')[0];
            expect($video['pix_fmt'])->toBe('yuv420p')
                ->and([$video['width'], $video['height']])->toBe([32, 24]);

            if (MediaOptimizationService::hasZscale()) {
                expect($video['color_transfer'] ?? null)->toBe('bt709')
                    ->and($video['color_primaries'] ?? null)->toBe('bt709');
            }
        });

        it('scales to the output size before tone mapping HDR video', function () {
            $ffmpeg = tempnam(sys_get_temp_dir(), 'ffmpeg');
            file_put_contents($ffmpeg, implode("\n", [
                '#!/bin/sh',
                'case " $* " in *" -filters "*) echo " ..C zscale V->V Apply resizing"; exit 0;; esac',
                'printf "%s\n" "$@" > "$0.args"',
                'exit 1',
            ])."\n");
            chmod($ffmpeg, 0755);
            config(['klog.media_optimization.ffmpeg_path' => $ffmpeg, 'klog.media_optimization.video_max_dimension' => 32]);

            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/hdr.mov'), [
                ...testSourceInput('64x48'), '-vf', 'format=yuv420p10le', '-c:v', 'libx265',
                '-x265-params', 'log-level=error:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc',
                '-color_primaries', 'bt2020', '-color_trc', 'arib-std-b67', '-colorspace', 'bt2020nc', '-tag:v', 'hvc1', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'hdr', 'path' => 'uploads/2026/03/hdr.mov']);

            try {
                expect(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(ProcessFailedException::class);
                $args = file("{$ffmpeg}.args", FILE_IGNORE_NEW_LINES);
            } finally {
                @unlink("{$ffmpeg}.args");
                unlink($ffmpeg);
            }

            expect($args[array_search('-vf', $args, true) + 1])->toBe(
                'scale=32:24:out_range=tv,zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=tonemap=mobius,zscale=t=bt709:m=bt709:r=tv,setsar=1,format=yuv420p',
            )->and(array_slice($args, array_search('-color_primaries', $args, true), 6))
                ->toBe(['-color_primaries', 'bt709', '-color_trc', 'bt709', '-colorspace', 'bt709']);
        });

        it('skips an audio track FFmpeg cannot decode and keeps the next one', function () {
            $disk = Storage::disk('local');
            $path = $disk->path('uploads/2026/03/spatial.mov');
            makeVideo($this->ffmpeg, $path, [
                '-f', 'lavfi', '-i', 'testsrc=size=64x48:rate=5', '-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000',
                '-f', 'lavfi', '-i', 'sine=frequency=880:sample_rate=48000', '-t', '1', '-map', '0:v', '-map', '1:a', '-map', '2:a',
                '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-c:a', 'aac', '-ac:a:0', '2', '-ac:a:1', '1', '-f', 'mov',
            ]);
            markFirstAudioTrackAsApac($path);
            $media = Media::factory()->mov()->create(['filename' => 'spatial', 'path' => 'uploads/2026/03/spatial.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $audio = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/spatial.mp4')), 'audio');
            expect($audio)->toHaveCount(1)
                ->and($audio[0]['codec_name'])->toBe('aac')
                ->and($audio[0]['channels'])->toBe(1);
        });

        it('converts without sound and logs a warning when no audio track can be decoded', function () {
            Log::spy();

            $disk = Storage::disk('local');
            $path = $disk->path('uploads/2026/03/silent.mov');
            makeVideo($this->ffmpeg, $path, [
                '-f', 'lavfi', '-i', 'testsrc=size=64x48:rate=5', '-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000',
                '-t', '1', '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-c:a', 'aac', '-ac', '2', '-f', 'mov',
            ]);
            markFirstAudioTrackAsApac($path);
            $media = Media::factory()->mov()->create(['filename' => 'silent', 'path' => 'uploads/2026/03/silent.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            expect(streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/silent.mp4')), 'audio'))->toBe([]);
            Log::shouldHaveReceived('warning')->once()->withArgs(
                fn (string $message, array $context): bool => $message === "Video for Media #{$media->id} has no decodable audio track; converted without sound"
                    && count($context['codecs']) === 1,
            );
        });

        it('downmixes more than two audio channels to stereo', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/surround.mov'), [
                '-f', 'lavfi', '-i', 'testsrc=size=64x48:rate=5', '-f', 'lavfi', '-i', 'sine=frequency=440:sample_rate=48000',
                '-t', '1', '-pix_fmt', 'yuv420p', '-c:v', 'libx264', '-c:a', 'aac', '-ac', '6', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'surround', 'path' => 'uploads/2026/03/surround.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $audio = streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/surround.mp4')), 'audio');
            expect($audio)->toHaveCount(1)
                ->and($audio[0]['channels'])->toBe(2);
        });

        it('refuses a truncated WebM', function () {
            $disk = Storage::disk('local');
            $path = $disk->path('uploads/2026/03/cut.webm');
            makeVideo($this->ffmpeg, $path, [
                ...testSourceInput('64x48', 5), '-pix_fmt', 'yuv420p', '-c:v', 'libvpx-vp9', '-deadline', 'realtime', '-cpu-used', '8', '-f', 'webm',
            ]);
            file_put_contents($path, substr(file_get_contents($path), 0, intdiv(filesize($path), 2)));
            $media = Media::factory()->mov()->create(['mime_type' => MimeType::WEBM_VIDEO->value, 'filename' => 'cut', 'path' => 'uploads/2026/03/cut.webm']);

            expect(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(RuntimeException::class, 'ended prematurely')
                ->and($disk->exists('uploads/2026/03/cut.mp4'))->toBeFalse()
                ->and($disk->exists('uploads/2026/03/cut.webm'))->toBeTrue()
                ->and($media->fresh()->path)->toBe('uploads/2026/03/cut.webm');
        });

        it('refuses a video of more than 8192x4320 pixels before converting it', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/huge.mov'), [
                '-f', 'lavfi', '-i', 'color=size=8194x4320:rate=5', '-frames:v', '1', '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'huge', 'path' => 'uploads/2026/03/huge.mov']);

            expect(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(RuntimeException::class, 'Video is 8194x4320, more than 8192x4320 pixels')
                ->and($disk->exists('uploads/2026/03/huge.mp4'))->toBeFalse()
                ->and($media->fresh()->path)->toBe('uploads/2026/03/huge.mov');
        });

        it('drops a frame over 8192x4320 pixels that the stream header did not declare', function () {
            // MJPEG in Matroska (what a video/webm upload is demuxed as): a VP9 encode of the large frame needs about 4 GB of memory.
            $disk = Storage::disk('local');
            $mjpeg = ['-pix_fmt', 'yuvj420p', '-c:v', 'mjpeg', '-f', 'matroska'];
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/small.mkv'), ['-f', 'lavfi', '-i', 'color=size=64x48:rate=5', '-t', '1', ...$mjpeg]);
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/large.mkv'), ['-f', 'lavfi', '-i', 'color=size=8194x4320:rate=5', '-frames:v', '1', ...$mjpeg]);
            $disk->put('uploads/2026/03/parts.txt', "file 'small.mkv'\nfile 'large.mkv'\n");
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/growing.webm'), [
                '-f', 'concat', '-i', $disk->path('uploads/2026/03/parts.txt'), '-c', 'copy', '-f', 'matroska',
            ]);
            $countFrames = fn (string $path, string $entry): int => (int) trim((new Process([
                $this->ffprobe, '-v', 'error', '-select_streams', 'v:0', $entry === 'nb_read_packets' ? '-count_packets' : '-count_frames',
                '-show_entries', "stream={$entry}", '-of', 'default=noprint_wrappers=1:nokey=1', $path,
            ]))->mustRun()->getOutput());
            $media = Media::factory()->mov()->create(['mime_type' => MimeType::WEBM_VIDEO->value, 'filename' => 'growing', 'path' => 'uploads/2026/03/growing.webm']);

            expect(streamsOfType(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/growing.webm')), 'video')[0]['width'])->toBe(64)
                ->and($countFrames($disk->path('uploads/2026/03/growing.webm'), 'nb_read_packets'))->toBe(6);

            (new MediaOptimizationService)->optimizeVideo($media);

            expect($countFrames($disk->path('uploads/2026/03/growing.mp4'), 'nb_read_frames'))->toBe(5);
        });

        it('refuses a video that states no length and runs past three hours', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/endless.webm'), [
                '-f', 'lavfi', '-i', 'color=size=16x16:rate=1', '-t', '10802', '-c:v', 'libvpx', '-deadline', 'realtime', '-cpu-used', '8', '-b:v', '1k', '-live', '1', '-f', 'webm',
            ]);
            $media = Media::factory()->mov()->create(['mime_type' => MimeType::WEBM_VIDEO->value, 'filename' => 'endless', 'path' => 'uploads/2026/03/endless.webm']);

            expect(probeVideoFile($this->ffprobe, $disk->path('uploads/2026/03/endless.webm'))['format']['duration'] ?? null)->toBeNull()
                ->and(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(RuntimeException::class, 'Video is longer than 10800 s')
                ->and($disk->exists('uploads/2026/03/endless.mp4'))->toBeFalse()
                ->and($media->fresh()->path)->toBe('uploads/2026/03/endless.webm');
        });

        it('refuses a video longer than three hours before converting it', function () {
            $disk = Storage::disk('local');
            makeVideo($this->ffmpeg, $disk->path('uploads/2026/03/long.mov'), [
                '-f', 'lavfi', '-i', 'color=size=16x16:rate=1/1000', '-t', '10801', '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p', '-f', 'mov',
            ]);
            $media = Media::factory()->mov()->create(['filename' => 'long', 'path' => 'uploads/2026/03/long.mov']);

            expect(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(RuntimeException::class, 'more than 10800 s')
                ->and($disk->exists('uploads/2026/03/long.mp4'))->toBeFalse()
                ->and($media->fresh()->path)->toBe('uploads/2026/03/long.mov');
        });
    });
});
