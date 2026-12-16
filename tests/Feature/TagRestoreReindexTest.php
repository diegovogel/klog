<?php

use App\Models\Memory;
use App\Models\Tag;
use App\Models\User;
use App\Services\SearchService;
use Illuminate\Database\Events\QueryExecuted;
use Illuminate\Support\Facades\DB;

/**
 * Tag "garden" on the memory, trash the tag by hand (no route trashes a tag),
 * then reindex the memory so its FTS row no longer carries the tag name.
 */
function memoryIndexedWhileGardenTrashed(): array
{
    $memory = Memory::factory()->create(['title' => 'Planting day']);
    $memory->attachTagNames(['garden']);

    $tag = Tag::where('slug', 'garden')->firstOrFail();
    $tag->delete();
    $memory->reindexSearch();

    return [$memory, $tag];
}

function tagRestoreSearchIds(string $query): array
{
    return app(SearchService::class)->search($query, [])->pluck('id')->all();
}

describe('restoring a trashed tag', function () {
    it('reindexes the tag\'s other memories when POST /memories restores it from new_tags', function () {
        [$memory] = memoryIndexedWhileGardenTrashed();

        expect(tagRestoreSearchIds('garden'))->not->toContain($memory->id);

        $this->actingAs(User::factory()->create())
            ->post(route('memories.store'), [
                'title' => 'Weeding',
                'memory_date' => '2026-02-15',
                'new_tags' => ['garden'],
            ])
            ->assertRedirect('/');

        $newMemory = Memory::where('title', 'Weeding')->firstOrFail();

        expect(tagRestoreSearchIds('garden'))->toContain($memory->id, $newMemory->id);
    });

    it('reindexes the tag\'s other memories when findOrCreateByName restores it', function () {
        [$memory, $tag] = memoryIndexedWhileGardenTrashed();

        $restored = Tag::findOrCreateByName('Garden');

        expect($restored->id)->toBe($tag->id)
            ->and($restored->trashed())->toBeFalse()
            ->and(DB::table('memories_fts')->where('rowid', $memory->id)->value('tag_names'))->toBe('garden')
            ->and(tagRestoreSearchIds('garden'))->toContain($memory->id);
    });

    it('reindexes the tag\'s other memories when the tag is restored directly', function () {
        [$memory, $tag] = memoryIndexedWhileGardenTrashed();

        $tag->restore();

        expect(DB::table('memories_fts')->where('rowid', $memory->id)->value('tag_names'))->toBe('garden')
            ->and(tagRestoreSearchIds('garden'))->toContain($memory->id);
    });

    it('rolls back the restore and the reindex with the caller\'s transaction', function () {
        [$memory] = memoryIndexedWhileGardenTrashed();

        try {
            DB::transaction(function () use ($memory): void {
                Tag::findOrCreateByName('garden');

                expect(DB::table('memories_fts')->where('rowid', $memory->id)->value('tag_names'))->toBe('garden');

                throw new DomainException('rollback');
            });
        } catch (DomainException) {
        }

        expect(Tag::withTrashed()->where('slug', 'garden')->first()->trashed())->toBeTrue()
            ->and(DB::table('memories_fts')->where('rowid', $memory->id)->value('tag_names'))->toBe('')
            ->and(tagRestoreSearchIds('garden'))->not->toContain($memory->id);
    });

    it('does not reindex trashed memories', function () {
        [$liveMemory] = memoryIndexedWhileGardenTrashed();
        $trashedMemory = Memory::factory()->create(['title' => 'Old plot']);
        $trashedMemory->tags()->attach(Tag::withTrashed()->where('slug', 'garden')->value('id'));
        $trashedMemory->delete();

        expect(DB::table('memories_fts')->where('rowid', $trashedMemory->id)->exists())->toBeFalse();

        Tag::findOrCreateByName('garden');

        expect(DB::table('memories_fts')->where('rowid', $trashedMemory->id)->exists())->toBeFalse()
            ->and(tagRestoreSearchIds('garden'))->toContain($liveMemory->id);
    });

    it('does not reindex other memories when the tag was never trashed', function () {
        $memory = Memory::factory()->create(['title' => 'Planting day']);
        $memory->attachTagNames(['garden']);

        $ftsWrites = 0;
        DB::listen(function (QueryExecuted $query) use (&$ftsWrites): void {
            if (str_contains($query->sql, 'memories_fts')) {
                $ftsWrites++;
            }
        });

        Tag::findOrCreateByName('garden');

        expect($ftsWrites)->toBe(0);
    });
});
