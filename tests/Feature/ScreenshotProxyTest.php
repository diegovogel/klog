<?php

use App\Services\HostValidator;
use App\Services\ScreenshotProxy;
use Symfony\Component\Process\ExecutableFinder;
use Symfony\Component\Process\Process;

/**
 * Send raw bytes to the proxy and return everything it sends back.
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

function freePort(): int
{
    $server = stream_socket_server('tcp://127.0.0.1:0');
    $port = (int) substr(strrchr(stream_socket_get_name($server, false), ':'), 1);
    fclose($server);

    return $port;
}

describe('screenshot proxy', function () {
    beforeEach(function () {
        requireTool((new ExecutableFinder)->find('node') !== null, 'node');

        $this->docroot = sys_get_temp_dir().'/klog-proxy-target-'.uniqid();
        mkdir($this->docroot);
        file_put_contents($this->docroot.'/index.php', '<?php echo "internal secret";');
        $this->targetPort = freePort();
        $this->target = new Process([PHP_BINARY, '-S', '127.0.0.1:'.$this->targetPort, '-t', $this->docroot]);
        $this->target->start();
        $this->target->waitUntil(fn (string $type, string $output): bool => str_contains($output, 'started'));

        $this->proxy = new ScreenshotProxy;
    });

    afterEach(function () {
        $this->proxy->stop();
        $this->target->stop(1);
        array_map('unlink', glob($this->docroot.'/*'));
        rmdir($this->docroot);
    });

    it('refuses every non-public address, by tunnel or plain request', function () {
        $address = $this->proxy->start();
        $port = $this->targetPort;

        foreach (['127.0.0.1', 'localhost', '[::1]', '[::ffff:127.0.0.1]', '[::ffff:7f00:1]', '0.0.0.0', '169.254.169.254', '10.0.0.1', '100.64.0.1', '[64:ff9b::7f00:1]', '[fd00::1]'] as $host) {
            expect(throughProxy($address, "CONNECT {$host}:{$port} HTTP/1.1\r\nHost: {$host}:{$port}\r\n\r\n"))
                ->toStartWith('HTTP/1.1 403', "CONNECT {$host}")
                ->and(throughProxy($address, "GET http://{$host}:{$port}/ HTTP/1.1\r\nHost: {$host}:{$port}\r\nConnection: close\r\n\r\n"))
                ->toStartWith('HTTP/1.1 403', "GET http://{$host}");
        }

        expect($this->target->getErrorOutput())->not->toContain('GET /');
    });

    it('passes requests to an address the list allows, by tunnel or plain request', function () {
        $subnets = array_values(array_diff(HostValidator::nonPublicSubnets(), ['127.0.0.0/8']));
        $address = $this->proxy->start($subnets);
        $host = '127.0.0.1:'.$this->targetPort;

        expect(throughProxy($address, "GET http://{$host}/ HTTP/1.1\r\nHost: {$host}\r\nConnection: close\r\n\r\n"))
            ->toStartWith('HTTP/1.1 200')
            ->toContain('internal secret')
            ->and(throughProxy($address, "CONNECT {$host} HTTP/1.1\r\nHost: {$host}\r\n\r\nGET / HTTP/1.1\r\nHost: {$host}\r\nConnection: close\r\n\r\n"))
            ->toStartWith("HTTP/1.1 200 Connection Established\r\n\r\nHTTP/1.1 200")
            ->toContain('internal secret');
    });

    it('stops when asked', function () {
        $address = $this->proxy->start();
        $this->proxy->stop();

        expect(@stream_socket_client('tcp://'.$address, $errno, $error, 1))->toBeFalse();
    });
});
