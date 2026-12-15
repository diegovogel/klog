<?php

namespace App\Services;

use RuntimeException;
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
     * Start the proxy and return its address, host:port on 127.0.0.1.
     *
     * @param  array<int, string>|null  $refusedSubnets  defaults to HostValidator::nonPublicSubnets()
     */
    public function start(?array $refusedSubnets = null): string
    {
        // Where Browsershot looks for node too (its default include path).
        $node = (new ExecutableFinder)->find('node', null, ['/usr/local/bin', '/opt/homebrew/bin']);
        if ($node === null) {
            throw new RuntimeException('node is not installed, so the screenshot proxy cannot run');
        }

        $this->process = new Process(
            [$node, resource_path('node/screenshot-proxy.cjs')],
            env: ['KLOG_NON_PUBLIC_SUBNETS' => json_encode($refusedSubnets ?? HostValidator::nonPublicSubnets())],
        );
        $this->process->start();

        $deadline = microtime(true) + self::STARTUP_TIMEOUT_SECONDS;
        while (microtime(true) < $deadline && $this->process->isRunning()) {
            $line = strtok($this->process->getOutput(), "\n");
            $port = $line === false ? null : (json_decode($line, true)['port'] ?? null);

            if (is_int($port)) {
                return '127.0.0.1:'.$port;
            }

            usleep(20_000);
        }

        $error = trim($this->process->getErrorOutput());
        $this->stop();

        throw new RuntimeException('The screenshot proxy did not start'.($error !== '' ? ": {$error}" : ''));
    }

    public function stop(): void
    {
        $this->process?->stop(1);
        $this->process = null;
    }
}
