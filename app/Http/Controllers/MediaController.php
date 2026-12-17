<?php

namespace App\Http\Controllers;

use App\Enums\MimeType;
use App\Models\Media;
use Illuminate\Support\Facades\Storage;
use Symfony\Component\HttpFoundation\BinaryFileResponse;

class MediaController extends Controller
{
    /**
     * Serve a media file to a signed-in user.
     *
     * The response is marked private so shared caches never keep a member's
     * media (`BinaryFileResponse` marks itself public by default, after any
     * headers passed in, so only setPrivate() changes it). A CR, LF or NUL in
     * the stored original filename becomes a space: PHP refuses a header holding
     * any of them, which made the request fail with a 500. Go maps the same three
     * (its net/http maps only CR and LF), so both send the same header (register
     * row D76).
     */
    public function show(string $filename): BinaryFileResponse
    {
        $media = Media::where('filename', $filename)->firstOrFail();

        $disk = Storage::disk($media->disk);

        abort_unless($disk->exists($media->path), 404);

        $contentType = MimeType::tryFrom($media->mime_type)?->value ?? 'application/octet-stream';
        $displayName = str_replace(["\r", "\n", "\0"], ' ', $media->original_filename);
        $disposition = 'inline; filename="'.addcslashes($displayName, '"\\').'"';

        return response()->file($disk->path($media->path), [
            'Content-Type' => $contentType,
            'Content-Disposition' => $disposition,
        ])->setPrivate();
    }
}
