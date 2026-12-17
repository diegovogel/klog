<?php

namespace App\Services;

use App\Models\Media;
use App\Models\UploadSession;
use Illuminate\Support\Facades\Storage;

class UploadCleanupService
{
    private const DISK = 'local';

    /**
     * Days a completed session is kept after it completed.
     */
    private const COMPLETED_SESSION_DAYS = 7;

    /**
     * Delete expired upload sessions and the files no media row uses (register row D9).
     *
     * An incomplete session older than the session TTL loses its row and its
     * chunk folder. A completed session older than 7 days loses its row, and its
     * assembled file unless a media row (soft deleted included) uses that path:
     * a session attached by an earlier version, which kept the row after
     * attaching, still names a file its media row shows. A completed session
     * that was never attached loses the file nothing shows.
     *
     * Rows are walked with eachById, not each: each pages with OFFSET, so
     * deleting inside it would skip every other page past the first.
     *
     * The completed-session branch can still race an attach of the same session
     * (the media check, then the attach commits, then the file goes). That needs
     * a session older than 7 days attached at the moment the cleanup runs, which
     * the upload script never does; the Go port closes it in one write.
     */
    public function run(): void
    {
        $disk = Storage::disk(self::DISK);

        UploadSession::query()
            ->whereNull('completed_at')
            ->where('created_at', '<', now()->subHours(config('klog.uploads.session_ttl', 24)))
            ->eachById(function (UploadSession $session) use ($disk): void {
                $disk->deleteDirectory($session->chunksDirectory());
                $session->delete();
            });

        UploadSession::query()
            ->whereNotNull('completed_at')
            ->where('completed_at', '<', now()->subDays(self::COMPLETED_SESSION_DAYS))
            ->eachById(function (UploadSession $session) use ($disk): void {
                if ($session->path && ! self::mediaUsesPath($session->path)) {
                    $disk->delete($session->path);
                }

                $session->delete();
            });
    }

    /**
     * Whether a media row, soft deleted or not, stores its file at this path.
     */
    public static function mediaUsesPath(string $path): bool
    {
        return Media::withTrashed()->where('path', $path)->exists();
    }
}
