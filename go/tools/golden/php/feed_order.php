<?php

// feed_order.json: the orders the feed and the memory card take from
// SQLite's plan in PHP, for go/internal/store (FeedPage, LoadCardData, the
// search row) and go/internal/memories (TestFeed_TieOrderMatchesPHP).
//
// Each scenario builds rows with the factories at fixed ids (inserted in
// the order given, which is not id order) inside a transaction that is
// rolled back, then asks the real GET / route closure for each page (its
// query: Memory::with('children', 'tags', 'user')->latest('memory_date')
// ->paginate(10)) without rendering it, since a NULL memory_date makes the
// card a 500 (D63). For each memory on a page, "cards" has what the
// MemoryCard component collects (media as getMedia() returns them, which is
// id order: the query has no ORDER BY and SQLite walks
// media_mediable_type_mediable_id_index, not the index with "order"; split
// into images, videos and audio clips; the clippings; each clipping's
// screenshot, its first live media row; the children of the eager load in
// child_memory row order and its tags in tag id order) and $memory->types,
// and "search" the memories_fts row the observer and reindexSearch() wrote.
// "tables" holds every row the scenario made, in id order, as the listed
// columns ("deleted_at" as whether the row is trashed; mediable_type is
// PHP's class name, which Go stores as "memory" or "web_clipping"), so a
// port can rebuild it with the same ids.
//
// "cards_plan" is EXPLAIN QUERY PLAN of every statement the first page of
// the "cards" scenario runs, in order, with its SQL and bindings. Those
// orders come from the planner, so "sqlite_version" records the SQLite PHP
// links: a golden written against another version may differ.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Models\Child;
use App\Models\Media;
use App\Models\Memory;
use App\Models\Tag;
use App\Models\User;
use App\Models\WebClipping;
use App\View\Components\MemoryCard;
use Illuminate\Http\Request;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\DB;

return golden_script(function (): array {
    if (Artisan::call('migrate', ['--force' => true]) !== 0) {
        throw new RuntimeException('migrate failed: '.Artisan::output());
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));

    $route = app('router')->getRoutes()->match(Request::create('http://localhost/', 'GET'));
    $feed = $route->getAction('uses');
    if (! $feed instanceof Closure) {
        throw new RuntimeException('GET / is not a closure route any more');
    }
    $page = function (int $n) use ($feed) {
        app()->instance('request', Request::create('http://localhost/', 'GET', ['page' => (string) $n]));

        return $feed()->getData()['memories'];
    };

    $memoryType = (new Memory)->getMorphClass();
    $clippingType = (new WebClipping)->getMorphClass();

    // [id, memory_date as stored (null: NULL), trashed]
    $memories = function (User $user, array $rows): void {
        foreach ($rows as [$id, $date, $trashed]) {
            $memory = Memory::factory()->create(['id' => $id, 'user_id' => $user->id, 'title' => "Memory {$id}",
                'content' => null, 'memory_date' => '2026-01-01']);
            DB::table('memories')->where('id', $id)->update(['memory_date' => $date]);
            if ($trashed) {
                $memory->delete();
            }
        }
    };

    $scenarios = [
        'three tied' => function (User $user) use ($memories): void {
            $memories($user, [[2, '2026-01-10 00:00:00', false], [3, '2026-01-10 00:00:00', false], [1, '2026-01-10 00:00:00', false]]);
        },
        'eleven with a tie across the page boundary' => function (User $user) use ($memories): void {
            $rows = [];
            foreach ([7, 2, 11, 4, 1, 9, 3, 10, 5, 8, 6] as $id) {
                $rows[] = [$id, $id <= 3 ? '2026-01-12 00:00:00' : '2026-01-10 00:00:00', false];
            }
            $memories($user, $rows);
        },
        'twenty-five with trashed rows, NULL and mixed formats' => function (User $user) use ($memories): void {
            $rows = [];
            foreach ([30, 1, 17, 5, 22, 9, 13, 26, 3, 19, 11, 7, 28, 15, 2, 24, 8, 20, 12, 4, 29, 16, 6, 27, 10, 21, 14, 25, 18, 23] as $id) {
                $date = match (true) {
                    $id % 10 === 0 => null,
                    $id % 7 === 0 => '2026-01-10',
                    $id % 9 === 0 => '2026-01-10T00:00:00',
                    $id % 3 === 0 => '2026-01-11 00:00:00',
                    $id % 4 === 0 => '2026-01-09 00:00:00',
                    default => '2026-01-10 00:00:00',
                };
                $rows[] = [$id, $date, in_array($id, [4, 13, 18, 22, 29], true)];
            }
            $memories($user, $rows);
        },
        'cards' => function (User $user) use ($memories, $memoryType, $clippingType): void {
            $memories($user, [[2, '2026-01-10 00:00:00', false], [1, '2026-01-10 00:00:00', false]]);
            Memory::whereKey(1)->update(['content' => '<p>text</p>']);

            // [id, mediable type, mediable id, type, mime, order, status, trashed]
            $media = [
                [3, $memoryType, 1, 'audio', 'audio/mpeg', 1, 'complete', false],
                [1, $memoryType, 1, 'image', 'image/jpeg', 2, 'complete', false],
                [2, $memoryType, 1, 'video', 'video/mp4', 0, 'complete', false],
                [5, $memoryType, 1, 'image', 'image/png', 1, 'complete', true],
                [4, $memoryType, 1, 'image', 'image/heic', 0, 'pending', false],
                [6, $memoryType, 1, 'audio', 'audio/wav', 0, 'processing', false],
                [11, $memoryType, 1, 'video', 'video/quicktime', 2, 'failed', false],
                [12, $memoryType, 2, 'image', 'image/gif', 0, 'complete', false],
                [7, $clippingType, 1, 'image', 'image/png', 1, 'complete', false],
                [9, $clippingType, 1, 'image', 'image/png', 0, 'complete', true],
                [8, $clippingType, 1, 'image', 'image/png', 0, 'complete', false],
                [10, $clippingType, 3, 'image', 'image/png', 5, 'complete', false],
            ];
            WebClipping::factory()->create(['id' => 3, 'memory_id' => 1, 'url' => 'https://example.com/three']);
            WebClipping::factory()->create(['id' => 1, 'memory_id' => 1, 'url' => 'https://example.com/one']);
            WebClipping::factory()->create(['id' => 2, 'memory_id' => 1, 'url' => 'https://example.com/two'])->delete();
            WebClipping::factory()->create(['id' => 4, 'memory_id' => 2, 'url' => 'https://example.com/four']);
            foreach ($media as [$id, $mediableType, $mediableId, $type, $mime, $order, $status, $trashed]) {
                $row = Media::factory()->create(['id' => $id, 'mediable_type' => $mediableType, 'mediable_id' => $mediableId,
                    'type' => $type, 'mime_type' => $mime, 'order' => $order, 'processing_status' => $status]);
                if ($trashed) {
                    $row->delete();
                }
            }

            foreach ([[1, 'zebra'], [2, 'apple'], [3, 'mango'], [4, 'kiwi'], [5, 'fig']] as [$id, $name]) {
                Tag::factory()->create(['id' => $id, 'name' => $name, 'slug' => $name]);
            }
            Tag::whereKey(4)->first()->delete();
            foreach ([[1, 'Zed'], [2, 'Amy'], [3, 'Max'], [4, 'Bea']] as [$id, $name]) {
                Child::factory()->create(['id' => $id, 'name' => $name]);
            }
            Child::whereKey(4)->first()->delete();

            $one = Memory::findOrFail(1);
            $two = Memory::findOrFail(2);
            $two->tags()->attach([5, 2]);
            $one->tags()->attach([3, 1, 4, 2]);
            $one->children()->attach([3, 1, 4, 2]);
            $two->children()->attach([2]);
            $one->reindexSearch();
            $two->reindexSearch();
        },
    ];

    $ids = fn ($collection): array => $collection->pluck('id')->values()->all();
    $out = [];
    $plan = null;
    foreach ($scenarios as $name => $build) {
        DB::beginTransaction();
        try {
            $user = User::factory()->create(['name' => 'Golden']);
            $build($user);

            $table = fn (string $name, array $columns): array => DB::table($name)->orderBy('id')->get($columns)
                ->map(fn ($r) => array_map(fn (string $c) => $c === 'deleted_at' ? $r->{$c} !== null : $r->{$c}, $columns))->all();
            $tables = [
                'memories' => $table('memories', ['id', 'title', 'content', 'memory_date', 'deleted_at']),
                'media' => $table('media', ['id', 'mediable_type', 'mediable_id', 'type', 'mime_type', 'order', 'processing_status', 'deleted_at']),
                'web_clippings' => $table('web_clippings', ['id', 'memory_id', 'url', 'deleted_at']),
                'tags' => $table('tags', ['id', 'name', 'slug', 'deleted_at']),
                'children' => $table('children', ['id', 'name', 'deleted_at']),
                'memory_tag' => $table('memory_tag', ['id', 'memory_id', 'tag_id']),
                'child_memory' => $table('child_memory', ['id', 'memory_id', 'child_id']),
            ];
            $total = Memory::count();
            $pages = [];
            $cards = [];
            for ($n = 1; $n === 1 || ($n - 1) * 10 < $total; $n++) {
                if ($name === 'cards' && $n === 1) {
                    DB::enableQueryLog();
                    DB::flushQueryLog();
                }
                $paginator = $page($n);
                $pageCards = [];
                foreach ($paginator as $memory) {
                    if ($memory->memory_date === null) {
                        $pageCards[] = ['id' => $memory->id, 'memory_date' => null];

                        continue;
                    }
                    $card = new MemoryCard($memory);
                    $pageCards[] = [
                        'id' => $memory->id,
                        'types' => $memory->types,
                        'media' => $ids($card->media),
                        'images' => $ids($card->images),
                        'videos' => $ids($card->videos),
                        'audio' => $ids($card->audioClips),
                        'clippings' => $card->webClippings->map(fn (WebClipping $c) => [
                            'id' => $c->id,
                            'screenshot' => $c->screenshot?->id,
                        ])->all(),
                        'children' => $ids($card->children),
                        'tags' => $ids($card->tags),
                    ];
                }
                if ($name === 'cards' && $n === 1) {
                    $plan = array_map(function (array $q): array {
                        $details = array_map(fn ($r) => $r->detail, DB::select('EXPLAIN QUERY PLAN '.$q['query'], $q['bindings']));

                        return ['sql' => $q['query'], 'bindings' => $q['bindings'], 'plan' => $details];
                    }, DB::getQueryLog());
                    DB::disableQueryLog();
                }
                $pages[] = $ids($paginator->getCollection());
                $cards = array_merge($cards, $pageCards);
            }
            $search = array_map(fn ($r) => (array) $r, DB::select('SELECT rowid, title, content, tag_names, clipping_urls FROM memories_fts ORDER BY rowid'));
        } finally {
            DB::rollBack();
        }
        $out[] = ['name' => $name, 'tables' => $tables, 'pages' => $pages, 'cards' => $cards, 'search' => $search];
    }

    $feedQuery = Memory::query()->latest('memory_date')->forPage(1, 10);

    return [
        'sqlite_version' => DB::selectOne('select sqlite_version() as v')->v,
        'feed_sql' => $feedQuery->toSql(),
        'feed_plan' => array_map(fn ($r) => $r->detail, DB::select('EXPLAIN QUERY PLAN '.$feedQuery->toSql(), $feedQuery->getBindings())),
        'scenarios' => $out,
        'cards_plan' => $plan,
    ];
});
