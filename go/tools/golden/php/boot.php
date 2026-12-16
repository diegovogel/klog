<?php

// Boots the Laravel app for one golden generator, inside the scratch folder the
// Go runner made (go/tools/golden/php.go), then prints the generator's result
// as JSON on stdout.
//
//   php boot.php GENERATOR.php     (working directory: the PHP checkout)
//
// The runner builds the whole environment, so the checkout's .env can only
// fill names the runner leaves unset. Nothing runs until every path the app
// can write to is proven to be inside KLOG_GOLDEN_TMP.

declare(strict_types=1);

function golden_fail(string $message): never
{
    fwrite(STDERR, "golden boot: {$message}\n");
    exit(3);
}

$tmp = getenv('KLOG_GOLDEN_TMP');
if (! is_string($tmp) || $tmp === '' || realpath($tmp) !== $tmp) {
    golden_fail('KLOG_GOLDEN_TMP must be the real path of the scratch folder');
}
$generator = $argv[1] ?? '';
if (! is_file($generator)) {
    golden_fail("no generator script {$generator}");
}

require getcwd().'/vendor/autoload.php';
$app = require getcwd().'/bootstrap/app.php';
$app->make(Illuminate\Contracts\Console\Kernel::class)->bootstrap();

$paths = [
    'storage' => storage_path(),
    'database' => config('database.connections.sqlite.database'),
    'views' => config('view.compiled'),
    'local_disk' => config('filesystems.disks.local.root'),
    'public_disk' => config('filesystems.disks.public.root'),
    'log' => config('logging.channels.single.path'),
    'session_files' => config('session.files'),
    'cache_files' => config('cache.stores.file.path'),
    'services_cache' => $app->getCachedServicesPath(),
    'packages_cache' => $app->getCachedPackagesPath(),
    'config_cache' => $app->getCachedConfigPath(),
    'routes_cache' => $app->getCachedRoutesPath(),
    'events_cache' => $app->getCachedEventsPath(),
    'temp' => sys_get_temp_dir(),
];
foreach ($paths as $name => $path) {
    if (! is_string($path) || ! str_starts_with(rtrim($path, '/').'/', $tmp.'/')) {
        golden_fail("{$name} = ".var_export($path, true)." is outside {$tmp}");
    }
}
if ($app->configurationIsCached() || $app->routesAreCached()) {
    golden_fail('a cached config or route file would override the environment');
}
$expected = [
    'database.default' => 'sqlite',
    'mail.default' => 'array',
    'cache.default' => 'array',
    'session.driver' => 'array',
    'queue.default' => 'sync',
    'logging.default' => 'stderr',
];
foreach ($expected as $key => $want) {
    if (config($key) !== $want) {
        golden_fail("{$key} = ".var_export(config($key), true).", want {$want}");
    }
}
if (! empty(config('database.connections.sqlite.url'))) {
    golden_fail('DB_URL is set and would replace the scratch database');
}

$result = (require $generator)($app);

echo json_encode($result, JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR);
