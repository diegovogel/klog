<?php

namespace App\Http\Controllers;

use App\Enums\MimeType;
use App\Http\Requests\CancelUploadRequest;
use App\Http\Requests\InitUploadRequest;
use App\Http\Requests\StoreChunkRequest;
use App\Models\UploadSession;
use Illuminate\Http\File;
use Illuminate\Http\JsonResponse;
use Illuminate\Support\Facades\Storage;
use Illuminate\Support\Str;
use Illuminate\Validation\ValidationException;

class UploadController extends Controller
{
    private const DISK = 'local';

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

    public function chunk(StoreChunkRequest $request, UploadSession $uploadSession): JsonResponse
    {
        if ($uploadSession->isComplete()) {
            return response()->json(['error' => 'Upload already complete.'], 409);
        }

        $chunkIndex = $request->validated('chunk_index');

        Storage::disk(self::DISK)->putFileAs(
            $uploadSession->chunksDirectory(),
            $request->file('chunk'),
            $chunkIndex.'.part',
        );

        $receivedIndices = $uploadSession->received_chunk_indices;

        if (! in_array($chunkIndex, $receivedIndices, true)) {
            $receivedIndices[] = $chunkIndex;
            $uploadSession->update([
                'received_chunks' => count($receivedIndices),
                'received_chunk_indices' => $receivedIndices,
            ]);
        }

        $uploadSession->refresh();

        if ($uploadSession->isComplete()) {
            $this->assembleFile($uploadSession);
        }

        return response()->json([
            'received' => $uploadSession->received_chunks,
            'total' => $uploadSession->total_chunks,
            'complete' => $uploadSession->isComplete(),
            'upload_id' => $uploadSession->id,
        ]);
    }

    public function cancel(CancelUploadRequest $request, UploadSession $uploadSession): JsonResponse
    {
        Storage::disk(self::DISK)->deleteDirectory($uploadSession->chunksDirectory());

        if ($uploadSession->path) {
            Storage::disk(self::DISK)->delete($uploadSession->path);
        }

        $uploadSession->delete();

        return response()->json([], 204);
    }

    /**
     * Join the chunks into one file and give it the type its contents show.
     *
     * The client's MIME type only chose the upload's route here. The assembled
     * bytes are sniffed with the same guesser as a direct upload's, because FFmpeg and ImageMagick
     * pick a decoder from a file's contents: a text playlist sent as video/quicktime
     * would otherwise reach FFmpeg and make it read other files on the server.
     *
     * @throws ValidationException when the contents are not a supported format.
     */
    private function assembleFile(UploadSession $session): void
    {
        $uuid = Str::uuid()->toString();

        $now = now();
        $directory = sprintf('uploads/%s/%s', $now->format('Y'), $now->format('m'));
        $assemblyPath = $directory.'/'.$uuid.'.part';

        $disk = Storage::disk(self::DISK);
        $disk->makeDirectory($directory);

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
            unlink($outputPath);
            throw new \RuntimeException("Assembled file size mismatch: expected {$session->total_size}, got {$actualSize}");
        }

        $disk->deleteDirectory($session->chunksDirectory());

        $type = MimeType::resolve((string) (new File($outputPath))->getMimeType(), $session->mime_type);

        if ($type === null) {
            $disk->delete($assemblyPath);
            $session->delete();

            throw ValidationException::withMessages([
                'chunk' => 'The file must be a supported image, video, or audio format.',
            ]);
        }

        $finalPath = $directory.'/'.$uuid.'.'.$type->extension();
        $disk->move($assemblyPath, $finalPath);

        $session->update([
            'mime_type' => $type->value,
            'path' => $finalPath,
            'completed_at' => now(),
        ]);
    }
}
