<?php

namespace App\Http\Controllers;

use App\Enums\MimeType;
use App\Http\Requests\CancelUploadRequest;
use App\Http\Requests\InitUploadRequest;
use App\Http\Requests\StoreChunkRequest;
use App\Models\UploadSession;
use App\Services\UploadCleanupService;
use App\Services\UploadStorageException;
use Closure;
use Illuminate\Contracts\Cache\Lock;
use Illuminate\Contracts\Cache\LockTimeoutException;
use Illuminate\Database\Eloquent\ModelNotFoundException;
use Illuminate\Http\File;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\UploadedFile;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\Facades\Storage;
use Illuminate\Support\Str;
use Illuminate\Validation\ValidationException;
use League\Flysystem\FilesystemException;

class UploadController extends Controller
{
    private const DISK = 'local';

    /**
     * Seconds a session's lock lives, so a request killed while holding it cannot wedge the session.
     */
    private const LOCK_SECONDS = 60;

    /**
     * Seconds a chunk request waits for its session's lock before failing with a 500.
     */
    private const LOCK_WAIT_SECONDS = 10;

    public function init(InitUploadRequest $request): JsonResponse
    {
        $session = UploadSession::create([
            'user_id' => $request->user()->id,
            'original_filename' => $request->validated('original_filename'),
            'mime_type' => $request->validated('mime_type'),
            'total_size' => $request->validated('total_size'),
            'total_chunks' => $request->validated('total_chunks'),
        ]);

        Storage::disk(self::DISK)->makeDirectory($session->chunksDirectory());

        return response()->json(['upload_id' => $session->id], 201);
    }

    /**
     * Store one chunk, and assemble the file when this chunk completes the set.
     *
     * Storing the part and recording its index run under a per-session lock of the
     * file cache store (shared by every FPM worker), so an overlapping retry can
     * neither lose an index nor make two requests assemble (register rows D6 and
     * D37). Under the lock the row is read again: a request that passed the first
     * 409 check can find the set completed by another (the same 409), and a row a
     * cancel deleted meanwhile is a 404 whose message names no id. Only the
     * request whose index completed the set assembles, after the lock is
     * released. A request that waits more than LOCK_WAIT_SECONDS for the lock
     * fails with a 500, which the upload script retries.
     *
     * An assembly that fails for any reason but the file's type takes this
     * chunk's index back, so that retry sends the chunk again and assembles
     * again (register row D146). A set short of the declared size stays
     * recorded, so the retry is the 409: the client chose those sizes, and
     * taking the index back would let it assemble the file again and again.
     *
     * The index is cast to an integer (register row D74): the integer rule also
     * accepts "+1" and "-0", which would otherwise name a second part for the
     * same index and leave assembly without its "1.part". Indices stored by
     * earlier versions are strings, read as integers for the same reason.
     *
     * @throws ValidationException when the stored parts and this chunk exceed the declared size.
     * @throws LockTimeoutException when another request holds the session's lock too long.
     * @throws UploadStorageException when the disk fails; the chunk is then not recorded.
     */
    public function chunk(StoreChunkRequest $request, UploadSession $uploadSession): JsonResponse
    {
        if ($uploadSession->isComplete()) {
            return $this->alreadyComplete();
        }

        $chunkIndex = (int) $request->validated('chunk_index');
        $chunk = $request->file('chunk');

        $storedBytes = 0;

        $completedNow = $this->uploadLock($uploadSession)->block(
            self::LOCK_WAIT_SECONDS,
            function () use ($uploadSession, $chunkIndex, $chunk, &$storedBytes): bool {
                $uploadSession->refresh();

                if ($uploadSession->isComplete()) {
                    abort($this->alreadyComplete());
                }

                $this->onFiles(
                    ['upload_id' => $uploadSession->id, 'chunk_index' => $chunkIndex],
                    function () use ($uploadSession, $chunkIndex, $chunk, &$storedBytes): void {
                        $storedBytes = $this->ensureWithinDeclaredSize($uploadSession, $chunkIndex, (int) $chunk->getSize());
                        $this->storePart($uploadSession, $chunkIndex, $chunk);
                    },
                );

                $receivedIndices = array_map('intval', $uploadSession->received_chunk_indices);

                if (! in_array($chunkIndex, $receivedIndices, true)) {
                    $receivedIndices[] = $chunkIndex;
                    $uploadSession->update([
                        'received_chunks' => count($receivedIndices),
                        'received_chunk_indices' => $receivedIndices,
                    ]);
                }

                return $uploadSession->isComplete();
            },
        );

        if ($completedNow) {
            try {
                $this->onFiles(['upload_id' => $uploadSession->id], fn () => $this->assembleFile($uploadSession));
            } catch (ValidationException $e) {
                throw $e;
            } catch (\Throwable $e) {
                $fileIsTheCause = $e instanceof UploadStorageException && ! $e->retryable;

                if ($storedBytes === $uploadSession->total_size && ! $fileIsTheCause) {
                    $this->takeBackChunk($uploadSession, $chunkIndex);
                }

                throw $e;
            }
        }

        return response()->json([
            'received' => $uploadSession->received_chunks,
            'total' => $uploadSession->total_chunks,
            'complete' => $uploadSession->isComplete(),
            'upload_id' => $uploadSession->id,
        ]);
    }

    /**
     * Cancel an upload: delete its session row, its chunk folder and its assembled file.
     *
     * The body runs under the session's lock, so a chunk being stored cannot
     * recreate the chunk folder after it is removed. The row is deleted first and
     * files are touched only when this request deleted it: an attach that
     * committed after the route binding loaded the row has deleted it already,
     * and the cancel is then the 404 naming no id (register row D9). The
     * assembled file is kept while a media row uses its path (deleteFiles).
     *
     * Assembly runs after the completing chunk releases the lock, so a cancel can
     * land while it runs: assembly then fails on a removed part, or finishes and
     * names its file in a row that is gone. That file stays with no row naming
     * it; the upload script never cancels a file still uploading, and the Go
     * port removes such a file (register row D9).
     *
     * @throws ModelNotFoundException when the row is gone by the time the lock is held.
     * @throws LockTimeoutException when another request holds the session's lock too long.
     */
    public function cancel(CancelUploadRequest $request, UploadSession $uploadSession, UploadCleanupService $cleanup): JsonResponse
    {
        $this->uploadLock($uploadSession)->block(self::LOCK_WAIT_SECONDS, function () use ($uploadSession, $cleanup): void {
            $deleted = UploadSession::whereKey($uploadSession->id)->delete();

            if ($deleted !== 1) {
                throw (new ModelNotFoundException)->setModel(UploadSession::class);
            }

            $cleanup->deleteFiles($uploadSession);
        });

        return response()->json([], 204);
    }

    /**
     * Write one part beside its name and rename it over it, so a failed write
     * leaves an earlier copy of the chunk as it was.
     *
     * @throws UploadStorageException when the disk refuses the part.
     */
    private function storePart(UploadSession $session, int $chunkIndex, UploadedFile $chunk): void
    {
        $disk = Storage::disk(self::DISK);
        $part = $session->chunksDirectory().$chunkIndex.'.part';

        // The local disk doesn't throw: a failure is only the return value.
        if ($disk->putFileAs($session->chunksDirectory(), $chunk, $chunkIndex.'.part.tmp') === false
            || ! $disk->move($part.'.tmp', $part)) {
            $disk->delete($part.'.tmp');

            throw new UploadStorageException('Could not write an upload chunk', [
                'upload_id' => $session->id,
                'chunk_index' => $chunkIndex,
            ]);
        }
    }

    /**
     * Run a step on a session's files, so that a warning or filesystem error,
     * which names them, becomes an exception that doesn't.
     *
     * @param  array<string, mixed>  $context
     *
     * @throws UploadStorageException
     */
    private function onFiles(array $context, Closure $step): void
    {
        try {
            $step();
        } catch (\ErrorException|FilesystemException $e) {
            throw UploadStorageException::from($e, $context);
        }
    }

    /**
     * Unrecord the chunk that completed a set whose assembly failed, so that a
     * retry of it is accepted. A failure here must not replace the assembly's
     * error: the upload is then stuck until the cleanup removes it.
     */
    private function takeBackChunk(UploadSession $session, int $chunkIndex): void
    {
        try {
            $this->uploadLock($session)->block(self::LOCK_WAIT_SECONDS, function () use ($session, $chunkIndex): void {
                $current = UploadSession::find($session->id);

                // A cancel took the row, or the file was stored after all.
                if ($current === null || $current->completed_at !== null) {
                    return;
                }

                $indices = array_values(array_diff(array_map('intval', $current->received_chunk_indices), [$chunkIndex]));
                $current->update(['received_chunks' => count($indices), 'received_chunk_indices' => $indices]);
            });
        } catch (\Throwable $e) {
            Log::warning('An upload could not be reopened after a failed assembly', [
                'upload_id' => $session->id,
                'chunk_index' => $chunkIndex,
                'error' => $e->getMessage(),
            ]);
        }
    }

    private function alreadyComplete(): JsonResponse
    {
        return response()->json(['error' => 'Upload already complete.'], 409);
    }

    /**
     * The lock that serializes the requests writing one upload session.
     *
     * It lives in the file cache store, not the default one (the array store in
     * the tests, whatever CACHE_STORE says in production): the file store's lock
     * holds across FPM workers on one server and is the one demo:reset already
     * relies on. Its TTL frees a session whose request died while holding it.
     */
    private function uploadLock(UploadSession $session): Lock
    {
        return Cache::store('file')->lock('upload:'.$session->id, self::LOCK_SECONDS);
    }

    /**
     * Refuse a chunk that would take the session's stored bytes past its declared size,
     * and return what they come to with it.
     *
     * Every part stored in the chunk folder counts, recorded or not (another
     * request may have stored one without recording its index yet), except the
     * part this chunk replaces, so a retried index never counts twice.
     *
     * @throws ValidationException when the stored parts and this chunk exceed the declared size.
     */
    private function ensureWithinDeclaredSize(UploadSession $session, int $chunkIndex, int $chunkSize): int
    {
        $disk = Storage::disk(self::DISK);
        $replacedPart = $session->chunksDirectory().$chunkIndex.'.part';
        $storedBytes = 0;

        foreach ($disk->files($session->chunksDirectory()) as $part) {
            if ($part !== $replacedPart && str_ends_with($part, '.part')) {
                $storedBytes += $disk->size($part);
            }
        }

        if ($storedBytes + $chunkSize > $session->total_size) {
            throw ValidationException::withMessages([
                'chunk' => 'The uploaded chunks exceed the file\'s size.',
            ]);
        }

        return $storedBytes + $chunkSize;
    }

    /**
     * Join the chunks into one file and give it the type its contents show.
     *
     * The client's MIME type only chose the upload's route here. The assembled
     * bytes are sniffed with the same guesser as a direct upload's, because FFmpeg and ImageMagick
     * pick a decoder from a file's contents: a text playlist sent as video/quicktime
     * would otherwise reach FFmpeg and make it read other files on the server.
     *
     * The chunk folder goes only once the row names the finished file, or with
     * the row of a refused one, so a failure leaves the parts for a retry and no
     * file without a row (register row D146).
     *
     * @throws ValidationException when the contents are not a supported format.
     * @throws UploadStorageException when the disk fails or the size is wrong.
     */
    private function assembleFile(UploadSession $session): void
    {
        $uuid = Str::uuid()->toString();

        $now = now();
        $directory = sprintf('uploads/%s/%s', $now->format('Y'), $now->format('m'));
        $assemblyPath = $directory.'/'.$uuid.'.part';

        $disk = Storage::disk(self::DISK);
        $disk->makeDirectory($directory);

        // The new file under its current name, which no row names yet.
        $unnamed = $assemblyPath;

        try {
            $outputPath = $disk->path($assemblyPath);
            $outputStream = fopen($outputPath, 'wb');

            for ($i = 0; $i < $session->total_chunks; $i++) {
                $chunkPath = $disk->path($session->chunksDirectory().$i.'.part');
                $chunkStream = fopen($chunkPath, 'rb');
                stream_copy_to_stream($chunkStream, $outputStream);
                fclose($chunkStream);
            }

            fclose($outputStream);

            $actualSize = filesize($outputPath);
            if ($actualSize !== $session->total_size) {
                // The sizes are the client's choice: they stay out of the message (D140).
                throw new UploadStorageException('Assembled file size mismatch', [
                    'upload_id' => $session->id,
                    'expected' => $session->total_size,
                    'got' => $actualSize,
                ]);
            }

            try {
                $detected = (string) (new File($outputPath))->getMimeType();
            } catch (\ErrorException $e) {
                // Contents can make the detector fail, and would again on each retry.
                throw UploadStorageException::from($e, ['upload_id' => $session->id], retryable: false);
            }

            $type = MimeType::resolve($detected, $session->mime_type);

            if ($type === null) {
                $session->delete();
                $disk->deleteDirectory($session->chunksDirectory());

                throw ValidationException::withMessages([
                    'chunk' => 'The file must be a supported image, video, or audio format.',
                ]);
            }

            $finalPath = $directory.'/'.$uuid.'.'.$type->extension();
            if (! $disk->move($assemblyPath, $finalPath)) {
                throw new UploadStorageException('Could not name the assembled upload', ['upload_id' => $session->id]);
            }
            $unnamed = $finalPath;

            $session->update([
                'mime_type' => $type->value,
                'path' => $finalPath,
                'completed_at' => now(),
            ]);
        } catch (\Throwable $e) {
            $disk->delete($unnamed);

            throw $e;
        }

        $disk->deleteDirectory($session->chunksDirectory());
    }
}
