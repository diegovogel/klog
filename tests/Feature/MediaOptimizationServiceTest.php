<?php

use App\Enums\MimeType;
use App\Models\Media;
use App\Services\MediaOptimizationService;
use Illuminate\Support\Facades\Storage;
use Symfony\Component\Process\Exception\ProcessFailedException;
use Symfony\Component\Process\ExecutableFinder;
use Symfony\Component\Process\Process;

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
        it('refuses a QuickTime upload that is an FFmpeg concat list pointing at another video', function () {
            $ffmpeg = (new ExecutableFinder)->find('ffmpeg');
            if ($ffmpeg === null || (new ExecutableFinder)->find('ffprobe') === null) {
                expect(getenv('CI'))->toBeFalsy('ffmpeg and ffprobe are required in CI');
                $this->markTestSkipped('ffmpeg is not installed in this environment');
            }

            Storage::fake('local');
            $disk = Storage::disk('local');
            $disk->makeDirectory('uploads/2026/03');
            (new Process([$ffmpeg, '-v', 'error', '-f', 'lavfi', '-i', 'testsrc=size=64x48:rate=5', '-t', '1',
                '-pix_fmt', 'yuv420p', $disk->path('uploads/2026/03/victim.mp4')]))->mustRun();
            $disk->put('uploads/2026/03/attacker.mov', "ffconcat version 1.0\nfile victim.mp4\n");
            $media = Media::factory()->mov()->create(['filename' => 'attacker', 'path' => 'uploads/2026/03/attacker.mov']);

            expect(fn () => (new MediaOptimizationService)->optimizeVideo($media))->toThrow(ProcessFailedException::class)
                ->and($disk->exists('uploads/2026/03/attacker.mp4'))->toBeFalse()
                ->and($media->fresh()->path)->toBe('uploads/2026/03/attacker.mov');
        });

        it('still converts a real QuickTime video', function () {
            $ffmpeg = (new ExecutableFinder)->find('ffmpeg');
            if ($ffmpeg === null || (new ExecutableFinder)->find('ffprobe') === null) {
                expect(getenv('CI'))->toBeFalsy('ffmpeg and ffprobe are required in CI');
                $this->markTestSkipped('ffmpeg is not installed in this environment');
            }

            Storage::fake('local');
            $disk = Storage::disk('local');
            $disk->makeDirectory('uploads/2026/03');
            (new Process([$ffmpeg, '-v', 'error', '-f', 'lavfi', '-i', 'testsrc=size=64x48:rate=5', '-t', '1',
                '-pix_fmt', 'yuv420p', $disk->path('uploads/2026/03/clip.mov')]))->mustRun();
            $media = Media::factory()->mov()->create(['filename' => 'clip', 'path' => 'uploads/2026/03/clip.mov']);

            (new MediaOptimizationService)->optimizeVideo($media);

            $media->refresh();
            expect($media->path)->toBe('uploads/2026/03/clip.mp4')
                ->and($media->mime_type)->toBe('video/mp4')
                ->and($media->metadata)->toMatchArray(['width' => 64, 'height' => 48])
                ->and($disk->exists('uploads/2026/03/clip.mov'))->toBeFalse();
        });

        it('refuses a HEIC upload that is really an SVG', function () {
            if (! extension_loaded('imagick')) {
                expect(getenv('CI'))->toBeFalsy('the imagick extension is required in CI');
                $this->markTestSkipped('the imagick extension is not installed in this environment');
            }

            Storage::fake('local');
            $disk = Storage::disk('local');
            $disk->put('uploads/2026/03/drawing.heic', '<svg xmlns="http://www.w3.org/2000/svg" width="4" height="4"><rect width="4" height="4" fill="red"/></svg>');
            $media = Media::factory()->heic()->create(['filename' => 'drawing', 'path' => 'uploads/2026/03/drawing.heic']);

            expect(fn () => (new MediaOptimizationService)->convertImage($media))->toThrow(ImagickException::class)
                ->and($disk->exists('uploads/2026/03/drawing.jpg'))->toBeFalse();
        });
    });
});
