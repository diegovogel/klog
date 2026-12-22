<?php

use App\Http\Middleware\ValidateCsrfToken;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Symfony\Component\Process\Process;
use Tests\TestCase;

/*
|--------------------------------------------------------------------------
| Test Case
|--------------------------------------------------------------------------
|
| The closure you provide to your test functions is always bound to a specific PHPUnit test
| case class. By default, that class is "PHPUnit\Framework\TestCase". Of course, you may
| need to change it using the "pest()" function to bind a different classes or traits.
|
*/

pest()->extend(TestCase::class)
    ->use(RefreshDatabase::class)
    ->in('Feature');

/*
|--------------------------------------------------------------------------
| Expectations
|--------------------------------------------------------------------------
|
| When you're writing tests, you often need to check that values meet certain conditions. The
| "expect()" function gives you access to a set of "expectations" methods that you can use
| to assert different things. Of course, you may extend the Expectation API at any time.
|
*/

expect()->extend('toBeOne', function () {
    return $this->toBe(1);
});

/*
|--------------------------------------------------------------------------
| Functions
|--------------------------------------------------------------------------
|
| While Pest is very powerful out-of-the-box, you may have some testing code specific to your
| project that you don't want to repeat in every file. Here you can also expose helpers as
| global functions to help you to reduce the number of lines of code in your test files.
|
*/

/**
 * Skip a test that needs a tool this machine lacks, except in CI, where a
 * missing tool fails the test so it can never pass by being skipped.
 */
function requireTool(bool $available, string $name): void
{
    if ($available) {
        return;
    }

    expect(getenv('CI'))->toBeFalsy("{$name} is required in CI");
    test()->markTestSkipped("{$name} is not installed in this environment");
}

/**
 * Make the CSRF middleware check tokens in this test: Laravel skips the token
 * check (not the app's cross-origin header check) while running unit tests.
 */
function enforceCsrfTokens(): void
{
    app()->instance(ValidateCsrfToken::class, new class(app(), app('encrypter')) extends ValidateCsrfToken
    {
        protected function runningUnitTests(): bool
        {
            return false;
        }
    });
}

/**
 * Serve a PHP script on 127.0.0.1 for one test: every request runs it.
 *
 * @return array{0: Process, 1: int, 2: string} the server, its port, and the folder to delete afterwards
 */
function serveTestScript(string $php): array
{
    $folder = sys_get_temp_dir().'/klog-test-server-'.bin2hex(random_bytes(8));
    mkdir($folder);
    file_put_contents($folder.'/router.php', $php);

    $socket = stream_socket_server('tcp://127.0.0.1:0');
    $port = (int) substr(strrchr(stream_socket_get_name($socket, false), ':'), 1);
    fclose($socket);

    $server = new Process([PHP_BINARY, '-S', '127.0.0.1:'.$port, $folder.'/router.php']);
    $server->start();
    // start() can read the line itself, and waitUntil() sees only what is read
    // after it is called.
    $started = fn (): bool => str_contains($server->getErrorOutput(), 'started');
    $started() || $server->waitUntil($started);

    return [$server, $port, $folder];
}

/**
 * Send raw bytes to a proxy and return everything it sends back.
 */
function throughProxy(string $proxy, string $bytes): string
{
    $socket = stream_socket_client('tcp://'.$proxy, $errno, $error, 5);
    stream_set_timeout($socket, 5);
    fwrite($socket, $bytes);

    $reply = '';
    while (! feof($socket)) {
        $chunk = fread($socket, 8192);
        if ($chunk === '' || $chunk === false) {
            break;
        }
        $reply .= $chunk;
    }
    fclose($socket);

    return $reply;
}
