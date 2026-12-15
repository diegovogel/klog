<?php

// schema.json: the schema a fresh `php artisan migrate` builds, as SQLite
// itself reports it (sqlite_master and the table, index and foreign key
// pragmas), plus the migration names in the order they ran. TestSchema_MatchesLaravel
// (go/internal/store) compares the Go schema with it.

declare(strict_types=1);

use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\DB;

return function ($app): array {
    $code = Artisan::call('migrate', ['--force' => true]);
    if ($code !== 0) {
        throw new RuntimeException("migrate exited {$code}:\n".Artisan::output());
    }

    $db = DB::connection();
    $rows = fn (string $sql): array => array_map(fn ($r) => (array) $r, $db->select($sql));

    $master = $rows("SELECT type, name, tbl_name, sql FROM sqlite_master WHERE name NOT LIKE 'sqlite_autoindex_%' ORDER BY type, name");

    $tables = [];
    foreach ($master as $entry) {
        if ($entry['type'] !== 'table') {
            continue;
        }
        $name = $entry['name'];
        $quoted = '"'.str_replace('"', '""', $name).'"';
        $indexes = [];
        foreach ($rows("PRAGMA index_list({$quoted})") as $index) {
            $iq = '"'.str_replace('"', '""', $index['name']).'"';
            $index['columns'] = array_column($rows("PRAGMA index_info({$iq})"), 'name');
            unset($index['seq']);
            $indexes[] = $index;
        }
        usort($indexes, fn ($a, $b) => strcmp($a['name'], $b['name']));
        $tables[$name] = [
            'columns' => $rows("PRAGMA table_info({$quoted})"),
            'indexes' => $indexes,
            'foreign_keys' => $rows("PRAGMA foreign_key_list({$quoted})"),
        ];
    }

    return [
        'migrations' => array_column($rows('SELECT migration FROM migrations ORDER BY id'), 'migration'),
        'master' => $master,
        'tables' => $tables,
    ];
};
