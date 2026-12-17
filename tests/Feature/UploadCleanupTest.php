<?php

use App\Models\Media;
use App\Models\UploadSession;
use App\Models\User;
use App\Services\UploadCleanupService;
use Illuminate\Support\Facades\Storage;

/**
 * Create a completed upload session whose assembled file is on the fake local disk.
 */
function createCompletedUploadWithFile(int $completedDaysAgo, string $path): UploadSession
{
    Storage::disk('local')->put($path, 'assembled file');

    return UploadSession::create([
        'user_id' => User::factory()->create()->id,
        'original_filename' => 'done.jpg',
        'mime_type' => 'image/jpeg',
        'total_size' => 14,
        'total_chunks' => 1,
        'received_chunks' => 1,
        'received_chunk_indices' => [0],
        'completed_at' => now()->subDays($completedDaysAgo),
        'path' => $path,
    ]);
}

describe('upload cleanup', function () {
    it('deletes incomplete sessions older than the configured TTL', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        // Create the session 25 hours ago
        $this->travel(-25)->hours();
        $old = UploadSession::create([
            'user_id' => $user->id,
            'original_filename' => 'old.mp4',
            'mime_type' => 'video/mp4',
            'total_size' => 5000000,
            'total_chunks' => 3,
            'received_chunks' => 1,
            'received_chunk_indices' => [0],
        ]);
        $this->travelBack();

        Storage::disk('local')->makeDirectory($old->chunksDirectory());
        Storage::disk('local')->put($old->chunksDirectory().'0.part', 'data');

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($old->id))->toBeNull();
        Storage::disk('local')->assertMissing($old->chunksDirectory().'0.part');
    });

    it('preserves incomplete sessions newer than the configured TTL', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $recent = UploadSession::create([
            'user_id' => $user->id,
            'original_filename' => 'recent.mp4',
            'mime_type' => 'video/mp4',
            'total_size' => 5000000,
            'total_chunks' => 3,
            'received_chunks' => 1,
            'received_chunk_indices' => [0],
        ]);

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($recent->id))->not->toBeNull();
    });

    it('deletes completed sessions older than 7 days', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $old = UploadSession::create([
            'user_id' => $user->id,
            'original_filename' => 'done.jpg',
            'mime_type' => 'image/jpeg',
            'total_size' => 5000,
            'total_chunks' => 1,
            'received_chunks' => 1,
            'received_chunk_indices' => [0],
            'completed_at' => now()->subDays(8),
            'path' => 'uploads/2026/03/test.jpg',
        ]);

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($old->id))->toBeNull();
    });

    it('deletes the file of a completed session no media row uses', function () {
        Storage::fake('local');
        $session = createCompletedUploadWithFile(completedDaysAgo: 8, path: 'uploads/2026/03/orphan.jpg');

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($session->id))->toBeNull();
        Storage::disk('local')->assertMissing('uploads/2026/03/orphan.jpg');
    });

    it('keeps the file of a completed session a media row still uses', function () {
        Storage::fake('local');
        $session = createCompletedUploadWithFile(completedDaysAgo: 8, path: 'uploads/2026/03/attached.jpg');
        $media = Media::factory()->image()->create(['path' => 'uploads/2026/03/attached.jpg']);

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($session->id))->toBeNull()
            ->and($media->fresh())->not->toBeNull();
        Storage::disk('local')->assertExists('uploads/2026/03/attached.jpg');
    });

    it('keeps the file of a completed session a soft deleted media row uses', function () {
        Storage::fake('local');
        $session = createCompletedUploadWithFile(completedDaysAgo: 8, path: 'uploads/2026/03/trashed.jpg');
        $media = Media::factory()->image()->create(['path' => 'uploads/2026/03/trashed.jpg']);
        $media->delete();

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($session->id))->toBeNull()
            ->and(Media::withTrashed()->find($media->id)?->trashed())->toBeTrue();
        Storage::disk('local')->assertExists('uploads/2026/03/trashed.jpg');
    });

    it('keeps a completed session newer than 7 days and its file', function () {
        Storage::fake('local');
        $session = createCompletedUploadWithFile(completedDaysAgo: 6, path: 'uploads/2026/03/recent.jpg');

        app(UploadCleanupService::class)->run();

        expect(UploadSession::find($session->id))->not->toBeNull();
        Storage::disk('local')->assertExists('uploads/2026/03/recent.jpg');
    });
});
