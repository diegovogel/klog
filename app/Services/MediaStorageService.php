<?php

namespace App\Services;

use App\Enums\MediaType;
use App\Enums\MimeType;
use App\Enums\ProcessingStatus;
use App\Jobs\OptimizeMedia;
use App\Models\Media;
use App\Models\Memory;
use App\Models\UploadSession;
use App\Models\WebClipping;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Storage;
use Illuminate\Support\Str;
use RuntimeException;

class MediaStorageService
{
    private const DISK = 'local';

    /**
     * Store uploaded files and attach them as Media to the given Memory.
     *
     * @param  array<int, UploadedFile>  $files
     * @return array<int, Media>
     */
    public function storeForMemory(Memory $memory, array $files): array
    {
        $mediaRecords = [];

        foreach (array_values($files) as $order => $file) {
            $mediaRecords[] = $this->storeFile($memory, $file, $order);
        }

        return $mediaRecords;
    }

    /**
     * Store a screenshot file and attach it as Media to the given WebClipping.
     */
    public function storeScreenshotForClipping(WebClipping $clipping, string $tempFilePath): Media
    {
        $uuid = Str::uuid()->toString();
        $filename = $uuid.'.png';

        $now = now();
        $directory = sprintf('uploads/%s/%s', $now->format('Y'), $now->format('m'));
        $path = $directory.'/'.$filename;

        // The local disk doesn't throw: an unchecked failure (a full disk)
        // would leave a media row whose file is missing or cut short.
        if (! Storage::disk(self::DISK)->put($path, file_get_contents($tempFilePath))) {
            Storage::disk(self::DISK)->delete($path);

            throw new RuntimeException("Could not write the screenshot to {$path}");
        }
        // As in storeFile(): a caller's rollback leaves no file without a row.
        DB::afterRollBack(fn () => Storage::disk(self::DISK)->delete($path));

        return $clipping->screenshot()->create([
            'filename' => $uuid,
            'original_filename' => 'screenshot.png',
            'mime_type' => 'image/png',
            'size' => filesize($tempFilePath),
            'disk' => self::DISK,
            'path' => $path,
            'type' => MediaType::IMAGE->value,
            'metadata' => null,
            'order' => 0,
        ]);
    }

    /**
     * Attach completed upload sessions as Media to the given Memory.
     *
     * Each session's row is deleted once its media row exists, so the file is
     * claimed (register row D9): the same id attached again, to this memory or
     * another, is a 404, and a cancel of it finds no row. The caller's
     * transaction (memories.store) keeps the row when the store fails.
     *
     * @param  array<int, string>  $uploadIds
     * @return array<int, Media>
     */
    public function attachUploadSessions(Memory $memory, array $uploadIds): array
    {
        $mediaRecords = [];

        foreach (array_values($uploadIds) as $order => $uploadId) {
            $session = UploadSession::where('id', $uploadId)
                ->where('user_id', auth()->id())
                ->whereNotNull('completed_at')
                ->firstOrFail();

            $filename = pathinfo($session->path, PATHINFO_FILENAME);

            $media = $memory->media()->create([
                'filename' => $filename,
                'original_filename' => $session->original_filename,
                'mime_type' => $session->mime_type,
                'size' => $session->total_size,
                'disk' => $session->disk,
                'path' => $session->path,
                'type' => MimeType::mediaTypeFromMime($session->mime_type),
                'metadata' => null,
                'order' => $order,
            ]);

            $this->dispatchOptimizationIfNeeded($media);
            $session->delete();
            $mediaRecords[] = $media;
        }

        return $mediaRecords;
    }

    private function storeFile(Memory $memory, UploadedFile $file, int $order): Media
    {
        $uuid = Str::uuid()->toString();
        $extension = $file->guessExtension() ?? $file->getClientOriginalExtension();
        $filename = $uuid.'.'.$extension;

        $now = now();
        $directory = sprintf('uploads/%s/%s', $now->format('Y'), $now->format('m'));
        $path = $directory.'/'.$filename;

        // As in storeScreenshotForClipping(): the failure is only the return value.
        if (Storage::disk(self::DISK)->putFileAs($directory, $file, $filename) === false) {
            Storage::disk(self::DISK)->delete($path);

            throw new UploadStorageException('Could not write the uploaded file', ['path' => $path]);
        }
        // memories.store holds a transaction: if it rolls back, no media row
        // will point at this file, so remove it. A no-op outside a transaction.
        DB::afterRollBack(fn () => Storage::disk(self::DISK)->delete($path));

        // StoreMemoryRequest's mimetypes rule already accepted the detected type.
        $type = MimeType::resolve((string) $file->getMimeType(), $file->getClientMimeType());

        $media = $memory->media()->create([
            'filename' => $uuid,
            'original_filename' => $file->getClientOriginalName(),
            'mime_type' => $type->value,
            'size' => $file->getSize(),
            'disk' => self::DISK,
            'path' => $path,
            'type' => $type->mediaType()->value,
            'metadata' => null,
            'order' => $order,
        ]);

        $this->dispatchOptimizationIfNeeded($media);

        return $media;
    }

    private function dispatchOptimizationIfNeeded(Media $media): void
    {
        $service = app(MediaOptimizationService::class);

        if ($service->needsOptimization($media)) {
            $media->update(['processing_status' => ProcessingStatus::Pending]);
            // The caller may hold a transaction (memories.store): a job for a
            // media row that is then rolled back must never be queued or run.
            // The job row is then a write of its own after the commit, so a
            // crash between the two leaves the media Pending (D10 in the
            // architecture doc; Go queues the job in the memory's Write).
            OptimizeMedia::dispatch($media->id)->afterCommit();
        }
    }
}
