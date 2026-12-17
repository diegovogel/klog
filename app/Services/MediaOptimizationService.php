<?php

namespace App\Services;

use App\Enums\MimeType;
use App\Enums\ProcessingStatus;
use App\Models\Media;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Storage;
use Imagick;
use RuntimeException;
use Symfony\Component\Process\Process;

class MediaOptimizationService
{
    /**
     * ImageMagick decoder for each type converted to JPEG. Without a prefix ImageMagick
     * picks the decoder from the file's contents, which would let a file named
     * .heic be read as SVG or MVG, formats that can reference other files.
     *
     * @var array<string, string>
     */
    private const IMAGICK_FORMATS = [
        'image/heic' => 'HEIC',
        'image/heif' => 'HEIC',
        'image/avif' => 'AVIF',
    ];

    /**
     * FFmpeg demuxer for each type re-encoded to MP4. A pinned demuxer, the file:
     * protocol and nothing else keep FFmpeg from following a playlist (concat,
     * HLS) to other files or to the network.
     *
     * @var array<string, string>
     */
    private const FFMPEG_FORMATS = [
        'video/quicktime' => 'mov',
        'video/webm' => 'matroska',
    ];

    /**
     * The decoders FFmpeg may use for a video, by decoder name: what phones and
     * browsers write. Anything else (DV, MPEG-2, Cinepak) fails to convert.
     */
    private const VIDEO_DECODERS = 'h264,hevc,vp8,vp9,libdav1d,av1,libaom-av1,mpeg4,prores,mjpeg,'
        .'aac,aac_fixed,mp3,mp3float,opus,libopus,vorbis,libvorbis,alac,flac,ac3,eac3,mp2,mp2float,'
        .'pcm_s16le,pcm_s16be,pcm_s24le,pcm_s24be,pcm_s32le,pcm_f32le,pcm_f32be,pcm_u8';

    /**
     * The audio codec names whose decoder is in VIDEO_DECODERS. A track in any
     * other codec is never mapped.
     *
     * @var list<string>
     */
    private const AUDIO_CODECS = [
        'aac', 'mp3', 'opus', 'vorbis', 'alac', 'flac', 'ac3', 'eac3', 'mp2',
        'pcm_s16le', 'pcm_s16be', 'pcm_s24le', 'pcm_s24be', 'pcm_s32le', 'pcm_f32le', 'pcm_f32be', 'pcm_u8',
    ];

    /**
     * 8192x4320. Larger videos are refused, and FFmpeg's decoder refuses any
     * frame above it, since a stream may change size after the header the
     * probe reads.
     */
    private const MAX_VIDEO_PIXELS = 35389440;

    private const MAX_VIDEO_SECONDS = 10800;

    /**
     * Whether each FFmpeg path has the zscale filter.
     *
     * @var array<string, bool>
     */
    private static array $zscale = [];

    public function needsOptimization(Media $media): bool
    {
        return $this->needsImageConversion($media) || $this->needsVideoOptimization($media);
    }

    public function needsImageConversion(Media $media): bool
    {
        return isset(self::IMAGICK_FORMATS[$media->mime_type]);
    }

    public function needsVideoOptimization(Media $media): bool
    {
        return isset(self::FFMPEG_FORMATS[$media->mime_type]);
    }

    /**
     * Convert a HEIC, HEIF or AVIF upload to JPEG (D29).
     *
     * Only image [0] is read: ImageMagick's HEIC coder reads the primary image
     * first. Without the index a file holding several images would convert its
     * last one. Stored filenames are UUIDs, so none already ends in a [n]
     * subimage spec.
     */
    public function convertImage(Media $media): void
    {
        $disk = Storage::disk($media->disk);
        $absolutePath = $disk->path($media->path);

        $maxDimension = config('klog.media_optimization.image_max_dimension', 2048);
        $quality = config('klog.media_optimization.image_quality', 85);

        $imagick = new Imagick;
        $imagick->readImage(self::IMAGICK_FORMATS[$media->mime_type].':'.$absolutePath.'[0]');
        $imagick->autoOrient();

        $width = $imagick->getImageWidth();
        $height = $imagick->getImageHeight();

        if ($width > $maxDimension || $height > $maxDimension) {
            $imagick->scaleImage($maxDimension, $maxDimension, true);
        }

        $imagick->setImageFormat('jpeg');
        $imagick->setImageCompressionQuality($quality);
        $imagick->stripImage();

        $directory = dirname($media->path);
        $newPath = $directory.'/'.$media->filename.'.jpg';
        $newAbsolutePath = $disk->path($newPath);

        $imagick->writeImage($newAbsolutePath);
        $imagick->destroy();

        if ($media->path !== $newPath) {
            $disk->delete($media->path);
        }

        $media->update([
            'path' => $newPath,
            'mime_type' => MimeType::JPEG->value,
            'size' => filesize($newAbsolutePath),
            'processing_status' => ProcessingStatus::Complete,
        ]);
    }

    /**
     * Re-encode a MOV or WebM upload to H.264 MP4 with the same arguments the Go
     * converter runs (D29), so both apps write the same bytes on one FFmpeg build.
     *
     * The command maps one picked video stream and at most one decodable audio
     * stream, fits the displayed (rotated, square-pixel) size inside the limit,
     * always scales to an even size in limited-range yuv420p, tone-maps HDR to
     * BT.709 when zscale exists, and drops every metadata tag and chapter
     * (location included).
     * Inputs over 8192x4320 pixels or 3 hours are refused before the encode, and
     * a WebM that ends early (FFmpeg exits 0 with a shorter video) after it. A
     * file that states no length (a browser recording) is encoded up to one
     * second past 3 hours and refused when the output runs past them, so a
     * longer video is never saved cut short (the original is deleted after a
     * conversion).
     */
    public function optimizeVideo(Media $media): void
    {
        $disk = Storage::disk($media->disk);
        $inputPath = $disk->path($media->path);
        $inputFormat = self::FFMPEG_FORMATS[$media->mime_type];

        $probe = $this->probe($inputPath, $inputFormat);

        $pickedVideo = self::pickVideo($probe['streams']);

        if ($pickedVideo === null) {
            throw new RuntimeException('No video stream');
        }

        [$videoIndex, $video] = $pickedVideo;
        $width = (int) ($video['width'] ?? 0);
        $height = (int) ($video['height'] ?? 0);

        if ($width * $height > self::MAX_VIDEO_PIXELS) {
            throw new RuntimeException("Video is {$width}x{$height}, more than 8192x4320 pixels");
        }

        $inputDuration = max((float) ($probe['format']['duration'] ?? 0), (float) ($video['duration'] ?? 0));

        if ($inputDuration > self::MAX_VIDEO_SECONDS) {
            throw new RuntimeException('Video is '.round($inputDuration).' s long, more than '.self::MAX_VIDEO_SECONDS.' s');
        }

        $pickedAudio = self::pickAudio($probe['streams']);

        if ($pickedAudio === null) {
            $audioCodecs = array_map(
                fn (array $stream): string => (string) ($stream['codec_name'] ?? ''),
                array_values(array_filter($probe['streams'], fn (array $stream): bool => ($stream['codec_type'] ?? null) === 'audio')),
            );

            if ($audioCodecs !== []) {
                Log::warning("Video for Media #{$media->id} has no decodable audio track; converted without sound", ['codecs' => $audioCodecs]);
            }
        }

        [$targetWidth, $targetHeight] = self::targetSize(
            self::squarePixelWidth($video),
            $height,
            self::rotation($video),
            (int) config('klog.media_optimization.video_max_dimension', 1080),
        );

        $directory = dirname($media->path);
        $newPath = $directory.'/'.$media->filename.'.mp4';
        $outputPath = $disk->path($newPath);

        $process = new Process($this->videoCommand(
            $inputFormat,
            $inputPath,
            $outputPath,
            $videoIndex,
            $pickedAudio,
            $targetWidth,
            $targetHeight,
            self::isHdr($video) && self::hasZscale(),
        ));
        $process->setTimeout(600);
        $process->mustRun();

        if (str_contains($process->getErrorOutput(), 'File ended prematurely')) {
            if ($media->path !== $newPath) {
                $disk->delete($newPath);
            }

            throw new RuntimeException('The video file ended prematurely: '.trim($process->getErrorOutput()));
        }

        // The output is the MP4 written above, which FFmpeg's mov demuxer reads.
        $outputProbe = $this->probe($outputPath, 'mov');
        $outputVideo = self::pickVideo($outputProbe['streams'])[1] ?? [];
        $outputDuration = (float) ($outputProbe['format']['duration'] ?? 0);

        if ($outputDuration > self::MAX_VIDEO_SECONDS) {
            if ($media->path !== $newPath) {
                $disk->delete($newPath);
            }

            throw new RuntimeException('Video is longer than '.self::MAX_VIDEO_SECONDS.' s');
        }

        if ($media->path !== $newPath) {
            $disk->delete($media->path);
        }

        $media->update([
            'path' => $newPath,
            'mime_type' => MimeType::MP4->value,
            'size' => filesize($outputPath),
            'processing_status' => ProcessingStatus::Complete,
            'metadata' => [
                'width' => (int) ($outputVideo['width'] ?? 0),
                'height' => (int) ($outputVideo['height'] ?? 0),
                'duration' => isset($outputVideo['duration'])
                    ? (float) $outputVideo['duration']
                    : (isset($video['duration']) ? (float) $video['duration'] : null),
            ],
        ]);
    }

    /**
     * Whether this FFmpeg has the zscale filter, which the HDR tone mapping needs.
     * Asked once per FFmpeg path per process.
     */
    public static function hasZscale(): bool
    {
        $ffmpeg = (string) config('klog.media_optimization.ffmpeg_path', 'ffmpeg');

        if (! isset(self::$zscale[$ffmpeg])) {
            $process = new Process([$ffmpeg, '-hide_banner', '-filters']);
            $process->setTimeout(60);
            $process->run();

            self::$zscale[$ffmpeg] = $process->isSuccessful()
                && preg_match('/^\s*\S+\s+zscale\s/m', $process->getOutput()) === 1;
        }

        return self::$zscale[$ffmpeg];
    }

    /**
     * The FFmpeg arguments for one conversion, the same list Go's converter runs.
     *
     * The filter chain always starts with the scale to the target size, then the
     * HDR tone mapping, so the 32-bit float zscale work runs at the output size,
     * not the stored one (4K to 1080x608 is a twelfth of the pixels; production
     * has one vCPU). One rule for every video: within the limit the scale only
     * evens the sides or squares the pixels, so the order costs nothing there.
     * The spike measured the other order (tone map, then scale); real HDR phone
     * samples on the server are the owner's check before the Go phase closes.
     *
     * The scale also pins limited range (out_range=tv): FFmpeg 8 otherwise keeps
     * a full-range source (MJPEG, some Android phones) full range, written as
     * yuvj420p, where 6.1 converts it. A limited-range source is unchanged.
     *
     * @param  array{0: int, 1: array<string, mixed>}|null  $pickedAudio
     * @return list<string>
     */
    private function videoCommand(
        string $inputFormat,
        string $inputPath,
        string $outputPath,
        int $videoIndex,
        ?array $pickedAudio,
        int $width,
        int $height,
        bool $toneMap,
    ): array {
        $ffmpeg = (string) config('klog.media_optimization.ffmpeg_path', 'ffmpeg');
        $crf = (string) config('klog.media_optimization.video_crf', 23);
        $preset = (string) config('klog.media_optimization.video_preset', 'ultrafast');

        $filters = ["scale={$width}:{$height}:out_range=tv"];

        if ($toneMap) {
            array_push(
                $filters,
                'zscale=t=linear:npl=100',
                'format=gbrpf32le',
                'zscale=p=bt709',
                'tonemap=tonemap=mobius',
                'zscale=t=bt709:m=bt709:r=tv',
            );
        }

        array_push($filters, 'setsar=1', 'format=yuv420p');

        $command = [
            $ffmpeg, '-nostdin', '-hide_banner', '-nostats', '-loglevel', 'error', '-timelimit', '3600', '-threads', '2',
            '-codec_whitelist', self::VIDEO_DECODERS, '-max_pixels', (string) self::MAX_VIDEO_PIXELS,
            '-protocol_whitelist', 'file', '-f', $inputFormat, '-i', 'file:'.$inputPath,
            '-map', '0:v:'.$videoIndex,
        ];

        if ($pickedAudio !== null) {
            array_push($command, '-map', '0:a:'.$pickedAudio[0]);
        }

        array_push(
            $command,
            '-sn', '-dn', '-map_metadata', '-1', '-map_chapters', '-1',
            '-vf', implode(',', $filters),
            '-c:v', 'libx264', '-crf', $crf, '-preset', $preset, '-threads', '2',
        );

        if ($toneMap) {
            array_push($command, '-color_primaries', 'bt709', '-color_trc', 'bt709', '-colorspace', 'bt709');
        }

        if ($pickedAudio !== null) {
            array_push($command, '-c:a', 'aac', '-b:a', '128k');

            if ((int) ($pickedAudio[1]['channels'] ?? 0) > 2) {
                array_push($command, '-ac', '2');
            }
        }

        array_push(
            $command,
            '-t', (string) (self::MAX_VIDEO_SECONDS + 1), '-movflags', '+faststart', '-f', 'mp4', '-y', 'file:'.$outputPath,
        );

        return $command;
    }

    /**
     * Every stream and the container of a video, as ffprobe reports them.
     *
     * @return array{streams: list<array<string, mixed>>, format: array<string, mixed>}
     */
    private function probe(string $path, string $format): array
    {
        $ffprobe = config('klog.media_optimization.ffprobe_path', 'ffprobe');

        $process = new Process([
            $ffprobe, '-v', 'error', '-protocol_whitelist', 'file', '-f', $format,
            '-show_streams', '-show_format', '-of', 'json', 'file:'.$path,
        ]);
        $process->setTimeout(60);
        $process->mustRun();

        $data = json_decode($process->getOutput(), true);

        return [
            'streams' => array_values(array_filter($data['streams'] ?? [], 'is_array')),
            'format' => is_array($data['format'] ?? null) ? $data['format'] : [],
        ];
    }

    /**
     * The video stream to convert, with its position among the video streams:
     * the first one that is not cover art, or a later one marked default when
     * the first is not.
     *
     * @param  list<array<string, mixed>>  $streams
     * @return array{0: int, 1: array<string, mixed>}|null
     */
    private static function pickVideo(array $streams): ?array
    {
        return self::pickStream($streams, 'video', fn (array $stream): bool => (int) ($stream['disposition']['attached_pic'] ?? 0) === 0);
    }

    /**
     * The audio stream to keep, with its position among the audio streams: the
     * first one in a codec FFmpeg may decode here (an iPhone's spatial audio
     * 'apac' is not), or a later one marked default when the first is not.
     *
     * @param  list<array<string, mixed>>  $streams
     * @return array{0: int, 1: array<string, mixed>}|null
     */
    private static function pickAudio(array $streams): ?array
    {
        return self::pickStream($streams, 'audio', fn (array $stream): bool => in_array($stream['codec_name'] ?? null, self::AUDIO_CODECS, true));
    }

    /**
     * @param  list<array<string, mixed>>  $streams
     * @param  callable(array<string, mixed>): bool  $usable
     * @return array{0: int, 1: array<string, mixed>}|null
     */
    private static function pickStream(array $streams, string $type, callable $usable): ?array
    {
        $picked = null;
        $pickedIsDefault = false;
        $ordinal = 0;

        foreach ($streams as $stream) {
            if (($stream['codec_type'] ?? null) !== $type) {
                continue;
            }

            $isDefault = (int) ($stream['disposition']['default'] ?? 0) === 1;

            if ($usable($stream) && ($picked === null || ($isDefault && ! $pickedIsDefault))) {
                $picked = [$ordinal, $stream];
                $pickedIsDefault = $isDefault;
            }

            $ordinal++;
        }

        return $picked;
    }

    /**
     * The rotation, in degrees, of the stream's display matrix (0 when it has none).
     *
     * @param  array<string, mixed>  $stream
     */
    private static function rotation(array $stream): int
    {
        foreach ($stream['side_data_list'] ?? [] as $sideData) {
            if (($sideData['side_data_type'] ?? null) === 'Display Matrix') {
                return (int) round((float) ($sideData['rotation'] ?? 0));
            }
        }

        return 0;
    }

    /**
     * The stored width in square pixels. An anamorphic source (old camcorder
     * MOVs: 720x480 at 32:27 shows as 853x480) would otherwise be squeezed by
     * the setsar=1 every conversion ends with.
     *
     * @param  array<string, mixed>  $stream
     */
    private static function squarePixelWidth(array $stream): int
    {
        $width = (int) ($stream['width'] ?? 0);
        $sampleAspectRatio = (string) ($stream['sample_aspect_ratio'] ?? '');

        if (preg_match('/^(\d+):(\d+)$/', $sampleAspectRatio, $matches) !== 1) {
            return $width;
        }

        [, $numerator, $denominator] = array_map('intval', $matches);

        if ($numerator === 0 || $denominator === 0 || $numerator === $denominator) {
            return $width;
        }

        return (int) round($width * $numerator / $denominator);
    }

    /**
     * The output size: the displayed size (sides swapped for a quarter turn)
     * fitted inside the limit on its long side, with both sides even, which
     * yuv420p H.264 needs. PHP's round and Go's math.Round both round half away
     * from zero, so the two apps agree.
     *
     * @return array{0: int, 1: int}
     */
    private static function targetSize(int $width, int $height, int $rotation, int $maxDimension): array
    {
        if ($rotation % 180 !== 0) {
            [$width, $height] = [$height, $width];
        }

        if ($width > $maxDimension || $height > $maxDimension) {
            if ($width >= $height) {
                $height = (int) round($height * $maxDimension / $width / 2) * 2;
                $width = $maxDimension;
            } else {
                $width = (int) round($width * $maxDimension / $height / 2) * 2;
                $height = $maxDimension;
            }
        }

        return [$width & ~1, $height & ~1];
    }

    /**
     * @param  array<string, mixed>  $stream
     */
    private static function isHdr(array $stream): bool
    {
        return in_array($stream['color_transfer'] ?? '', ['smpte2084', 'arib-std-b67'], true);
    }
}
