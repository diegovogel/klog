<?php

namespace App\Services;

use FilesystemIterator;
use RecursiveDirectoryIterator;
use RecursiveIteratorIterator;
use SplFileInfo;

/**
 * Lists the front-end files that are served as they are, with no build step,
 * and gives them a cache-busting address: /assets/{version}/{path}.
 *
 * The version is part of the path (not a query string) because the files load
 * each other with relative `@import` and `import` lines. A relative address
 * keeps the folder of the file it is written in, so every nested file gets
 * the same version in its address and none can be served stale.
 */
class AssetManifest
{
    private const CONTENT_TYPES = [
        'css' => 'text/css; charset=utf-8',
        'js' => 'text/javascript; charset=utf-8',
    ];

    /** @var array<string, string>|null */
    private ?array $files = null;

    private ?string $version = null;

    /**
     * @param  array<string, string>  $directories  Address prefix (for example "css") mapped to the folder it serves.
     */
    public function __construct(private readonly array $directories) {}

    /**
     * The first 16 hex characters of a SHA-256 hash over every asset file.
     *
     * Files are taken in byte order of their relative path. For each one the
     * hash is fed the path, a NUL byte, the file contents and another NUL byte.
     */
    public function version(): string
    {
        if ($this->version !== null) {
            return $this->version;
        }

        $hash = hash_init('sha256');

        foreach ($this->files() as $relativePath => $absolutePath) {
            hash_update($hash, $relativePath."\0");
            hash_update($hash, (string) file_get_contents($absolutePath));
            hash_update($hash, "\0");
        }

        return $this->version = substr(hash_final($hash), 0, 16);
    }

    /**
     * The address of an asset, for example url('css/app.css').
     */
    public function url(string $relativePath): string
    {
        return route('assets.show', ['version' => $this->version(), 'path' => $relativePath], false);
    }

    /**
     * The file on disk for a relative path, or null when it is not an asset.
     *
     * This is an exact lookup in the scanned list. The given path is never
     * used to build a filesystem path, so it cannot reach outside the folders.
     */
    public function path(string $relativePath): ?string
    {
        return $this->files()[$relativePath] ?? null;
    }

    public function contentType(string $relativePath): string
    {
        return self::CONTENT_TYPES[pathinfo($relativePath, PATHINFO_EXTENSION)];
    }

    /**
     * Every asset file, keyed by relative path (for example "js/lib/http.js")
     * and sorted by it in byte order. Links are skipped: a link could point
     * at a file outside the folders.
     *
     * @return array<string, string>
     */
    public function files(): array
    {
        if ($this->files !== null) {
            return $this->files;
        }

        $files = [];

        foreach ($this->directories as $prefix => $directory) {
            $directory = rtrim($directory, '/\\');

            if (! is_dir($directory)) {
                continue;
            }

            $iterator = new RecursiveIteratorIterator(
                new RecursiveDirectoryIterator($directory, FilesystemIterator::SKIP_DOTS)
            );

            /** @var SplFileInfo $file */
            foreach ($iterator as $file) {
                if ($file->isLink() || ! $file->isFile() || ! isset(self::CONTENT_TYPES[$file->getExtension()])) {
                    continue;
                }

                $relativeToDirectory = substr($file->getPathname(), strlen($directory) + 1);
                $relativePath = $prefix.'/'.str_replace(DIRECTORY_SEPARATOR, '/', $relativeToDirectory);

                $files[$relativePath] = $file->getPathname();
            }
        }

        ksort($files, SORT_STRING);

        return $this->files = $files;
    }
}
