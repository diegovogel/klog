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
     * An incomplete session older than the session TTL and a completed session
     * older than 7 days lose their row and their files (deleteFiles): a
     * completed session that was never attached loses the file nothing shows.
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
        // One outer group, so the id bound eachById appends applies to both kinds.
        UploadSession::query()
            ->where(fn ($expired) => $expired
                ->where(fn ($incomplete) => $incomplete
                    ->whereNull('completed_at')
                    ->where('created_at', '<', now()->subHours(config('klog.uploads.session_ttl', 24))))
                ->orWhere(fn ($completed) => $completed
                    ->whereNotNull('completed_at')
                    ->where('completed_at', '<', now()->subDays(self::COMPLETED_SESSION_DAYS))))
            ->eachById(function (UploadSession $session): void {
                $this->deleteFiles($session);
                $session->delete();
            });
    }

    /**
     * Delete a session's chunk folder, and its assembled file unless a media row uses it.
     *
     * A media row, soft deleted included, may store its file at the session's
     * path: a session attached by an earlier version, which kept the row after
     * attaching, still names a file its media row shows (register row D9).
     */
    public function deleteFiles(UploadSession $session): void
    {
        $disk = Storage::disk(self::DISK);
        $disk->deleteDirectory($session->chunksDirectory());

        if ($session->path && ! Media::withTrashed()->where('path', $session->path)->exists()) {
            $disk->delete($session->path);
        }
    }
}
