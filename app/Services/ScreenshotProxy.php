<?php

namespace App\Services;

use RuntimeException;
use Symfony\Component\Process\Exception\ProcessTimedOutException;
use Symfony\Component\Process\ExecutableFinder;
use Symfony\Component\Process\Process;

/**
 * Runs resources/node/screenshot-proxy.cjs, the forward proxy that keeps the
 * screenshot browser on public addresses, for the length of one capture.
 */
class ScreenshotProxy
{
    private const STARTUP_TIMEOUT_SECONDS = 5;

    private ?Process $process = null;

    /**
     * The node binary, looked for where Browsershot looks for it too (its
     * default include path), or null when there is none.
     */
    public static function nodeBinary(): ?string
    {
        return (new ExecutableFinder)->find('node', null, ['/usr/local/bin', '/opt/homebrew/bin']);
    }

    /**
     * Start the proxy and return its address, host:port on 127.0.0.1.
     *
     * @param  array<int, string>  $refusedSubnets
     */
    public function start(array $refusedSubnets = HostValidator::NON_PUBLIC_SUBNETS): string
    {
        $node = self::nodeBinary();
        if ($node === null) {
            throw new RuntimeException('node is not installed, so the screenshot proxy cannot run');
        }

        $this->process = new Process(
            [$node, resource_path('node/screenshot-proxy.cjs')],
            env: ['KLOG_NON_PUBLIC_SUBNETS' => json_encode($refusedSubnets)],
            timeout: self::STARTUP_TIMEOUT_SECONDS,
        );
        $this->process->start();

        $port = null;
        $listening = function () use (&$port): bool {
            $port = $this->lines()[0]['port'] ?? null;

            return is_int($port);
        };
        try {
            // On a busy machine start() can read the line itself, and
            // waitUntil() sees only what is read after it is called.
            $listening() || $this->process->waitUntil($listening);
        } catch (ProcessTimedOutException) {
            // Reported below, like an exit before listening.
        }

        if (! is_int($port)) {
            $error = trim($this->process->getErrorOutput());
            $this->stop();

            throw new RuntimeException('The screenshot proxy did not start'.($error !== '' ? ": {$error}" : ''));
        }

        // The startup timeout is only for waitUntil; a capture can take longer.
        $this->process->setTimeout(null);

        return '127.0.0.1:'.$port;
    }

    /**
     * The hosts the proxy has refused so far.
     *
     * @return array<int, string>
     */
    public function refusals(): array
    {
        return array_column(array_filter($this->lines(), fn (array $line): bool => isset($line['refused'])), 'refused');
    }

    /**
     * The hosts of the pages and frames the proxy has refused so far.
     *
     * @return array<int, string>
     */
    public function refusedDocuments(): array
    {
        return array_column(array_filter($this->lines(), fn (array $line): bool => ($line['document'] ?? false) === true), 'refused');
    }

    public function stop(): void
    {
        $this->process?->stop(1);
        $this->process = null;
    }

    /**
     * @return array<int, array<string, mixed>>
     */
    private function lines(): array
    {
        $lines = array_map(
            fn (string $line): mixed => json_decode($line, true),
            explode("\n", trim((string) $this->process?->getOutput())),
        );

        return array_values(array_filter($lines, 'is_array'));
    }
}
