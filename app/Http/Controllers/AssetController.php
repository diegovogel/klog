<?php

namespace App\Http\Controllers;

use App\Services\AssetManifest;
use Symfony\Component\HttpFoundation\BinaryFileResponse;

class AssetController extends Controller
{
    /**
     * Serve one front-end file from its versioned address.
     *
     * An address with any version but the current one is a 404, so a page from
     * before a deploy can never get new content cached under its old address.
     */
    public function show(AssetManifest $assets, string $version, string $path): BinaryFileResponse
    {
        abort_unless(hash_equals($assets->version(), $version), 404);

        $file = $assets->path($path);

        abort_if($file === null, 404);

        return response()->file($file, [
            'Content-Type' => $assets->contentType($path),
            'Cache-Control' => 'public, max-age=31536000, immutable',
        ]);
    }
}
