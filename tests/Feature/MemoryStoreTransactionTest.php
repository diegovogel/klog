<?php

use App\Models\Child;
use App\Models\Media;
use App\Models\Memory;
use App\Models\Tag;
use App\Models\UploadSession;
use App\Models\User;
use App\Models\WebClipping;
use App\Services\MediaOptimizationService;
use Illuminate\Http\UploadedFile;
use Illuminate\Queue\Events\JobProcessing;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Queue;
use Illuminate\Support\Facades\Storage;
use Illuminate\Support\Str;

/**
 * A completed upload session for the user, with its assembled file on disk.
 */
function storeTransactionUpload(User $user, string $mimeType = 'image/heic', string $extension = 'heic'): UploadSession
{
    $path = 'uploads/2026/03/'.Str::uuid()->toString().'.'.$extension;
    Storage::disk('local')->put($path, 'fake media data');

    return UploadSession::create([
        'user_id' => $user->id,
        'original_filename' => 'photo.'.$extension,
        'mime_type' => $mimeType,
        'total_size' => 15,
        'total_chunks' => 1,
        'received_chunks' => 1,
        'received_chunk_indices' => [0],
        'completed_at' => now(),
        'path' => $path,
    ]);
}

/**
 * Row counts of every table a memory store writes.
 *
 * @return array<string, int>
 */
function storeTransactionRowCounts(): array
{
    return collect(['memories', 'media', 'web_clippings', 'memory_tag', 'child_memory', 'tags', 'children', 'memories_fts'])
        ->mapWithKeys(fn (string $table) => [$table => DB::table($table)->count()])
        ->all();
}

describe('memory store transaction', function () {
    it('leaves no rows behind when an upload id is unknown', function () {
        Storage::fake('local');
        $user = User::factory()->create();
        $tag = Tag::factory()->create();
        $child = Child::factory()->create();
        $upload = storeTransactionUpload($user, 'image/jpeg', 'jpg');

        $before = storeTransactionRowCounts();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Half saved',
                'content' => '<p>Should never be stored</p>',
                'memory_date' => '2026-03-13',
                'uploads' => [$upload->id, Str::uuid()->toString()],
                'clippings' => ['https://example.com/article'],
                'tags' => [$tag->id],
                'new_tags' => ['Brand new tag'],
                'children' => [$child->id],
                'new_children' => ['Brand new child'],
            ])
            ->assertNotFound();

        expect(storeTransactionRowCounts())->toBe($before)
            ->and(Memory::withTrashed()->where('title', 'Half saved')->exists())->toBeFalse()
            ->and(UploadSession::find($upload->id))->not->toBeNull();
    });

    it('removes directly uploaded files when a later step rolls the memory back', function () {
        Storage::fake('local');
        $user = User::factory()->create();
        WebClipping::creating(function (): void {
            throw new RuntimeException('clipping insert failed');
        });

        $before = storeTransactionRowCounts();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Files left behind',
                'memory_date' => '2026-03-13',
                'media' => [UploadedFile::fake()->image('one.jpg'), UploadedFile::fake()->image('two.png')],
                'clippings' => ['https://example.com/article'],
            ])
            ->assertServerError();

        expect(storeTransactionRowCounts())->toBe($before)
            ->and(Storage::disk('local')->allFiles('uploads'))->toBe([]);
    });

    it('keeps directly uploaded files when the memory is stored', function () {
        Storage::fake('local');
        $user = User::factory()->create();

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Files kept',
                'memory_date' => '2026-03-13',
                'media' => [UploadedFile::fake()->image('one.jpg')],
            ])
            ->assertRedirect('/');

        $media = Memory::where('title', 'Files kept')->firstOrFail()->media;

        expect($media)->toHaveCount(1)
            ->and(Storage::disk('local')->allFiles('uploads'))->toBe([$media->first()->path]);
    });

    it('never runs an optimization job for a media row that was rolled back', function () {
        Storage::fake('local');
        $user = User::factory()->create();
        $upload = storeTransactionUpload($user);
        $this->partialMock(MediaOptimizationService::class, function ($mock): void {
            $mock->shouldReceive('convertImage')->andReturnNull();
        });

        $processed = [];
        Queue::before(function (JobProcessing $event) use (&$processed): void {
            $processed[] = $event->job->resolveName();
        });

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Rolled back',
                'memory_date' => '2026-03-13',
                'uploads' => [$upload->id, Str::uuid()->toString()],
            ])
            ->assertNotFound();

        expect($processed)->toBe([])
            ->and(Media::count())->toBe(0);
    });

    it('runs the optimization job only after the memory transaction commits', function () {
        Storage::fake('local');
        $user = User::factory()->create();
        $upload = storeTransactionUpload($user);
        $baseLevel = DB::transactionLevel();

        $levels = [];
        $this->partialMock(MediaOptimizationService::class, function ($mock) use (&$levels): void {
            $mock->shouldReceive('convertImage')->once()->andReturnUsing(function (Media $media) use (&$levels): void {
                $levels[] = DB::transactionLevel();
            });
        });

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Optimized later',
                'memory_date' => '2026-03-13',
                'uploads' => [$upload->id],
            ])
            ->assertRedirect('/');

        expect($levels)->toBe([$baseLevel]);
    });

    it('still stores and indexes every part of a valid memory', function () {
        Storage::fake('local');
        $user = User::factory()->create();
        $tag = Tag::factory()->create(['name' => 'Seaside']);
        $child = Child::factory()->create();
        $upload = storeTransactionUpload($user, 'image/jpeg', 'jpg');

        $this->actingAs($user)
            ->post(route('memories.store'), [
                'title' => 'Lighthouse picnic',
                'content' => '<p>Sandwiches by the water</p>',
                'memory_date' => '2026-03-13',
                'uploads' => [$upload->id],
                'clippings' => ['https://example.com/lighthouse'],
                'tags' => [$tag->id],
                'new_tags' => ['Windy'],
                'children' => [$child->id],
                'new_children' => ['Juniper'],
            ])
            ->assertRedirect('/');

        $memory = Memory::where('title', 'Lighthouse picnic')->firstOrFail();

        expect($memory->media)->toHaveCount(1)
            ->and($memory->webClippings->pluck('url')->all())->toBe(['https://example.com/lighthouse'])
            ->and($memory->tags->pluck('name')->sort()->values()->all())->toBe(['Seaside', 'Windy'])
            ->and($memory->children->pluck('name')->sort()->values()->all())->toBe(collect([$child->name, 'Juniper'])->sort()->values()->all())
            ->and(DB::table('memories_fts')->where('rowid', $memory->id)->exists())->toBeTrue();

        foreach (['lighthouse', 'sandwiches', 'windy', 'seaside'] as $term) {
            $results = $this->actingAs($user)->get(route('search', ['q' => $term]))->assertSuccessful()->viewData('results');

            expect($results->pluck('id')->all())->toBe([$memory->id]);
        }
    });
});
