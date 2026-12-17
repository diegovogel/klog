<?php

// memory_dates.json: how a memory_date is accepted, stored, read back and
// matched, for go/internal/validate (StoredDateTime, ParseStoredDateTime),
// go/internal/store (MemoriesForDelete, D65) and go/internal/cli (klog
// memories delete). The clock is frozen at 2026-01-15 12:00 UTC, as in
// validation.json.
//
// "store": StoreMemoryRequest's memory_date rule (bail, required,
// date_format:Y-m-d, before_or_equal:today; D67 fixed, which retired D60)
// over every memory_date validation.php sends, read from that file, and the
// extras below. "origins" says where a value comes from: "validation" (it is
// in validation.php), "d67" (a form the old date rule passed and timelib
// read, now refused), "d60" (a compact date the old rule passed and Eloquent
// stored as a Unix timestamp) or "extra". For a value that passes, "stored"
// is the text Memory::create wrote (read back with typeof), in a transaction
// rolled back. The rule runs on "in" as it is, without the global input
// middleware; "after_middleware" is what TrimStrings and
// ConvertEmptyStringsToNull make of it (null for an empty string), which is
// what an HTTP request with that value validates. So "2026-01-14 " is
// refused here but stored through HTTP: a test that posts a case must post
// after_middleware's verdict, not this one.
//
// "read": stored values written past the cast (a hand edit or an old row),
// and what each reader makes of them: the card ($memory->memory_date
// ->toDateString() and ->format('M j, Y')), the delete command's line
// (->format('Y-m-d')), and the create form's data-latest-memory-date
// (Carbon::parse(max(memory_date))->format('Y-m-d'), printed only when the
// max is truthy). A reader that throws gives {"error": class, "message"}.
//
// "delete": memory:delete --before=V -n over memories 1 (2024-01-15
// 00:00:00), 2 (2024-06-15 00:00:00), 3 (2023-05-01 00:00:00) and 4
// (0001-01-01 00:00:00), each run in a transaction rolled back: the
// command's output lines and the numbers n of the memories it soft-deleted.
// memory_date has NUMERIC affinity (Laravel declared it `date`), so a V
// SQLite reads as a number compares as a number and matches no text date
// (D65); a falsy V ("" or "0") means no filter. Memories 3 and 4 make a text
// comparison visible: as text, "2024" would match 3 and 4, "1e999" would
// match 4, and "0x1" (hex, which SQLite does not read as a number) matches 4.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Http\Requests\StoreMemoryRequest;
use App\Models\Memory;
use App\Models\User;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Contracts\Http\Kernel;
use Illuminate\Foundation\Http\Middleware\ConvertEmptyStringsToNull;
use Illuminate\Foundation\Http\Middleware\TrimStrings;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Validator;

return golden_script(function (): array {
    if (Artisan::call('migrate', ['--force' => true]) !== 0) {
        throw new RuntimeException('migrate failed: '.Artisan::output());
    }
    if (config('app.timezone') !== 'UTC') {
        throw new RuntimeException('the timezone is not the app default');
    }
    Carbon::setTestNow(Carbon::parse('2026-01-15 12:00:00', 'UTC'));
    $user = User::factory()->create(['name' => 'Golden']);

    // Every memory_date validation.php sends.
    $source = file_get_contents(__DIR__.'/validation.php');
    preg_match_all("/'memory_date' => '([^'\\\\]*)'/", $source, $m);
    $fromValidation = array_values(array_unique($m[1]));
    if (count($fromValidation) < 15) {
        throw new RuntimeException('found only '.count($fromValidation).' memory_date values in validation.php');
    }

    $inputs = array_map(fn (string $v): array => [$v, 'validation'], $fromValidation);
    foreach (['10 January 2026', '2026-01-10 +1 hour', '2026-01-10 first day of next month', '@1700000000', 'yesterday', 'now'] as $v) {
        $inputs[] = [$v, 'd67'];
    }
    foreach (['20260114', '2026-1-5'] as $v) {
        $inputs[] = [$v, 'd60'];
    }
    foreach (['2026-01-14', '2026-01-15', '0001-01-01', '1970-01-01', '1969-12-31', '2026-1-05', '2026-01-5',
        '+2026-01-14', '02026-01-14', '2026-01-14 ', ' 2026-01-14', "2026-01-14\n", '2026-01-14T00:00', '2026-02-29',
        '2026-04-31', '2026-00-10', '2026-01-00', '９９９９-01-01', '2026–01–14', '', '0', 'x'] as $v) {
        $inputs[] = [$v, 'extra'];
    }

    $request = new StoreMemoryRequest;
    $rules = ['memory_date' => $request->rules()['memory_date']];
    $messages = $request->messages();

    $global = app(Kernel::class)->getGlobalMiddleware();
    if (! in_array(TrimStrings::class, $global, true) || ! in_array(ConvertEmptyStringsToNull::class, $global, true)) {
        throw new RuntimeException('the global middleware no longer trims and nulls the input');
    }
    $afterMiddleware = function (string $value): ?string {
        $request = Request::create('http://localhost/memories', 'POST', ['memory_date' => $value]);
        $request = app(TrimStrings::class)->handle($request, fn (Request $r) => $r);
        $request = app(ConvertEmptyStringsToNull::class)->handle($request, fn (Request $r) => $r);

        return $request->input('memory_date');
    };

    $origins = [];
    foreach ($inputs as [$value, $origin]) {
        $origins[$value][] = $origin;
    }

    $store = [];
    foreach ($origins as $value => $from) {
        $value = (string) $value;
        $validator = Validator::make(['memory_date' => $value], $rules, $messages);
        $errors = $validator->errors()->get('memory_date');
        $stored = null;
        if ($errors === []) {
            DB::beginTransaction();
            try {
                $memory = Memory::create(['user_id' => $user->id, 'title' => 't', 'content' => null,
                    'memory_date' => $validator->validated()['memory_date']]);
                $row = DB::selectOne('SELECT memory_date AS v, typeof(memory_date) AS t FROM memories WHERE id = ?', [$memory->id]);
                $stored = ['value' => $row->v, 'typeof' => $row->t];
            } finally {
                DB::rollBack();
            }
        }
        $store[] = ['in' => golden_str($value), 'after_middleware' => golden_str($afterMiddleware($value)),
            'origins' => array_values(array_unique($from)), 'errors' => $errors, 'stored' => $stored];
    }

    // [stored value as written to the column, past the cast]
    $rawValues = ['2026-01-14 00:00:00', '2026-01-14', '2026-1-5', '2026-01-05 00:00:00', '2026-01-10 10:00:00',
        '1970-08-23 11:48:34', '2026-01-14T10:00:00Z', '2026-01-14T10:00:00+05:00', '2026-01-14 10:00:00+05:00',
        '2026-01-14 10:00:00.123456', '2026-01-14 10:00', '2026-02-30 00:00:00', '2026-02-30', '2026-13-01 00:00:00',
        '2026-01-14 24:00:00', '0000-00-00 00:00:00', '0001-01-01 00:00:00', '9999-12-31 23:59:59', ' 2026-01-14',
        '20260114', '1700000000', '0', '1.5', 'abc', '', null];
    $memory = Memory::create(['user_id' => $user->id, 'title' => 't', 'content' => null, 'memory_date' => '2026-01-01']);
    $attempt = function (Closure $f): mixed {
        try {
            return $f();
        } catch (Throwable $e) {
            return ['error' => get_class($e), 'message' => $e->getMessage()];
        }
    };
    $read = [];
    foreach ($rawValues as $raw) {
        DB::table('memories')->where('id', $memory->id)->update(['memory_date' => $raw]);
        $row = DB::selectOne('SELECT memory_date AS v, typeof(memory_date) AS t FROM memories WHERE id = ?', [$memory->id]);
        $max = Memory::max('memory_date');
        $read[] = [
            'written' => $raw,
            'stored' => ['value' => $row->v, 'typeof' => $row->t],
            'to_date_string' => $attempt(fn () => Memory::findOrFail($memory->id)->memory_date->toDateString()),
            'card' => $attempt(fn () => Memory::findOrFail($memory->id)->memory_date->format('M j, Y')),
            'delete_line' => $attempt(fn () => Memory::findOrFail($memory->id)->memory_date->format('Y-m-d')),
            'create_form' => $attempt(fn () => $max ? Carbon::parse($max)->format('Y-m-d') : null),
        ];
    }
    $memory->forceDelete();

    $first = Memory::create(['user_id' => $user->id, 'title' => 'Winter', 'content' => null, 'memory_date' => '2024-01-15']);
    $second = Memory::create(['user_id' => $user->id, 'title' => 'Summer', 'content' => null, 'memory_date' => '2024-06-15']);
    $third = Memory::create(['user_id' => $user->id, 'title' => 'Spring', 'content' => null, 'memory_date' => '2023-05-01']);
    $fourth = Memory::create(['user_id' => $user->id, 'title' => 'Ancient', 'content' => null, 'memory_date' => '0001-01-01']);
    $ids = [$first->id, $second->id, $third->id, $fourth->id];
    if ($ids !== range($ids[0], $ids[0] + 3)) {
        throw new RuntimeException('unexpected ids '.json_encode($ids));
    }
    $stored = DB::table('memories')->whereIn('id', $ids)->orderBy('id')->pluck('memory_date')->all();
    if ($stored !== ['2024-01-15 00:00:00', '2024-06-15 00:00:00', '2023-05-01 00:00:00', '0001-01-01 00:00:00']) {
        throw new RuntimeException('unexpected stored dates '.json_encode($stored));
    }

    $befores = ['2024-06-01', '2024-06-15', '2024-06-15 00:00:00', '2024-12-31', '2025', '2024', '20240601', ' 3',
        '3 ', "\t3\n", '3.5', '.5', '5.', '3e0', '1e999', '+3', '-3', '0x1', '3a', '  ', '', '0', 'a'];
    $delete = [];
    foreach ($befores as $before) {
        DB::beginTransaction();
        try {
            $code = Artisan::call('memory:delete', ['--before' => $before, '--no-interaction' => true]);
            $output = Artisan::output();
            $deleted = Memory::onlyTrashed()->whereIn('id', $ids)->orderBy('id')->pluck('id')->all();
        } finally {
            DB::rollBack();
        }
        $delete[] = [
            'before' => $before,
            'exit' => $code,
            'lines' => explode("\n", rtrim($output, "\n")),
            'deleted' => array_map(fn (int $id): int => array_search($id, $ids, true) + 1, $deleted),
        ];
    }

    return [
        'today' => Carbon::now()->toDateTimeString(),
        'store' => $store,
        'read' => $read,
        'delete_memories' => array_map(fn (int $i, string $title): array => ['n' => $i + 1, 'title' => $title, 'memory_date' => $stored[$i]],
            array_keys($stored), ['Winter', 'Summer', 'Spring', 'Ancient']),
        'delete' => $delete,
    ];
});
