<?php

namespace App\Console\Commands;

use App\Models\Media;
use App\Models\WebClipping;
use App\Services\MediaStorageService;
use App\Services\NonPublicUrlException;
use App\Services\ScreenshotService;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Storage;

class ScreenshotClippings extends Command
{
    protected $signature = 'clippings:screenshot
        {--limit=10 : Maximum number of clippings to process (0 for unlimited)}
        {--force : Recapture screenshots for all clippings, replacing existing ones}';

    protected $description = 'Capture screenshots for web clippings that don\'t have one yet';

    private const MAX_ATTEMPTS = 14;

    public function handle(ScreenshotService $screenshotService, MediaStorageService $mediaStorageService): int
    {
        if (! $screenshotService->isAvailable()) {
            $this->error('Browsershot is not installed. Run: php artisan clippings:install-screenshots');

            return self::FAILURE;
        }

        $force = $this->option('force');

        if ($force) {
            $query = WebClipping::query();
        } else {
            $query = WebClipping::whereDoesntHave('screenshot')
                ->where('screenshot_attempts', '<', self::MAX_ATTEMPTS);
        }

        $limit = (int) $this->option('limit');
        if ($limit > 0) {
            $query->limit($limit);
        }

        $clippings = $query->get();

        if ($clippings->isEmpty()) {
            $this->info('All web clippings already have screenshots.');

            return self::SUCCESS;
        }

        $total = $clippings->count();
        $this->info("Found {$total} web clipping(s) to screenshot.");

        $captured = 0;
        $failed = 0;

        foreach ($clippings as $clipping) {
            $clipping->increment('screenshot_attempts');
            $tempPath = null;

            try {
                $old = $force ? $clipping->screenshot : null;

                // An error page must not replace a screenshot of the real one.
                $tempPath = $screenshotService->capture($clipping->url, refuseErrorPage: $old !== null);
                // Together, so a failure leaves the clipping the one it had.
                $media = DB::transaction(function () use ($mediaStorageService, $clipping, $tempPath, $old): Media {
                    $media = $mediaStorageService->storeScreenshotForClipping($clipping, $tempPath);
                    $old?->delete();

                    return $media;
                });
                @unlink($tempPath);

                // Asked after the commit: a delete for good during the capture
                // has removed the clipping by now, and a later one finds this row.
                if (WebClipping::withTrashed()->whereKey($clipping->id)->doesntExist()) {
                    $media->forceDelete();
                    $old?->forceDelete();
                    Storage::disk('local')->delete(array_filter([$media->path, $old?->path]));
                    $failed++;
                    $this->warn("  Skipped, deleted during the capture: {$clipping->url}");

                    continue;
                }

                if ($old) {
                    Storage::disk('local')->delete($old->path);
                }

                $captured++;
                $this->line("  Captured: {$clipping->url}");
            } catch (NonPublicUrlException) {
                $failed++;
                $this->warn("  Skipped, not a public address: {$clipping->url}");
            } catch (\Throwable $e) {
                if ($tempPath) {
                    @unlink($tempPath);
                }

                $failed++;

                Log::error("Screenshot failed for WebClipping #{$clipping->id}", [
                    'url' => $clipping->url,
                    'error' => $e->getMessage(),
                ]);

                $this->warn("  Failed: {$clipping->url} — {$e->getMessage()}");
            }
        }

        $this->info("Captured {$captured}/{$total} screenshots. {$failed} failed.");

        $remaining = WebClipping::whereDoesntHave('screenshot')
            ->where('screenshot_attempts', '<', self::MAX_ATTEMPTS)
            ->count();
        if ($remaining > 0) {
            $this->info("{$remaining} clipping(s) still need screenshots.");
        }

        return self::SUCCESS;
    }
}
