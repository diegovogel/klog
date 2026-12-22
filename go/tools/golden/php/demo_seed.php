<?php

// demo_seed.json: the rows and files DemoSeeder leaves on an empty database,
// for go/internal/seed (TestDemo_SameAsPHP), for the default demo address and
// for one that collides with the co-parent's. It seeds as demo:reset does
// (migrate, db:seed, search:reindex), with the clock at the Go tests' start.
//
// What is random is left out: the photos' UUIDs read "UUID" (each row carries
// its file's sha256), and of the password hashes only whether the demo
// password opens the demo account. The morph class names are written as Go
// stores them, and media.disk is left out: the Go schema has no such column.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\User;
use Database\Seeders\DemoSeeder;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Hash;
use Illuminate\Support\Facades\Storage;

return golden_script(function (): array {
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));

    $run = function (string $command, array $options = []): void {
        if (Artisan::call($command, $options) !== 0) {
            throw new RuntimeException("{$command} failed: ".Artisan::output());
        }
    };
    $rows = fn (string $query): array => array_map(fn ($row): array => (array) $row, DB::select($query));

    $out = [];
    foreach (['demo@example.com', 'alex@example.com'] as $email) {
        config(['klog.is_demo' => true, 'klog.demo_email' => $email]);
        $run('migrate:fresh', ['--force' => true]);
        $run('db:seed', ['--class' => DemoSeeder::class, '--force' => true]);
        $run('search:reindex');

        $media = $rows('SELECT id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type,
            metadata, "order", created_at, updated_at, deleted_at, captured_at, processing_status FROM media ORDER BY id');
        $morphs = [App\Models\Memory::class => 'memory', App\Models\WebClipping::class => 'web_clipping'];
        foreach ($media as &$m) {
            $uuid = $m['filename'];
            if (preg_match('/^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/', $uuid) !== 1) {
                throw new RuntimeException("media {$m['id']}: filename {$uuid} is no UUID");
            }
            $m['sha256'] = hash('sha256', Storage::disk('local')->get($m['path']));
            $m['mediable_type'] = $morphs[$m['mediable_type']];
            $m['filename'] = 'UUID';
            $m['path'] = str_replace($uuid, 'UUID', $m['path']);
        }
        unset($m);

        $demo = User::where('email', $email)->firstOrFail();
        $out[$email] = [
            'demo_password_opens' => Hash::check(config('klog.demo_password'), $demo->password),
            'users' => $rows('SELECT id, name, email, role, email_verified_at, remember_token, created_at, updated_at,
                two_factor_method, deactivated_at, session_invalidated_at, session_epoch FROM users ORDER BY id'),
            'children' => $rows('SELECT id, name, created_at, updated_at, deleted_at FROM children ORDER BY id'),
            'memories' => $rows('SELECT id, user_id, title, content, memory_date, created_at, updated_at, deleted_at
                FROM memories ORDER BY id'),
            'media' => $media,
            'web_clippings' => $rows('SELECT id, memory_id, url, title, content, fetch_attempts, screenshot_attempts,
                created_at, updated_at, deleted_at FROM web_clippings ORDER BY id'),
            'tags' => $rows('SELECT id, name, slug, created_at, updated_at, deleted_at FROM tags ORDER BY id'),
            'memory_tag' => $rows('SELECT id, memory_id, tag_id, created_at, updated_at FROM memory_tag ORDER BY id'),
            'child_memory' => $rows('SELECT id, child_id, memory_id, created_at, updated_at FROM child_memory ORDER BY id'),
            'app_settings' => $rows('SELECT id, key, value, created_at, updated_at FROM app_settings ORDER BY id'),
            'memories_fts' => $rows('SELECT rowid, title, content, tag_names, clipping_urls FROM memories_fts
                ORDER BY rowid'),
        ];
    }

    return $out;
});
