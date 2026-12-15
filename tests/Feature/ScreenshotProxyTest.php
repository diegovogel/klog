<?php

use App\Services\HostValidator;
use App\Services\ScreenshotProxy;
use Illuminate\Support\Facades\File;

describe('screenshot proxy', function () {
    beforeEach(function () {
        requireTool(ScreenshotProxy::nodeBinary() !== null, 'node');

        [$this->target, $this->targetPort, $this->targetFolder] = serveTestScript('<?php echo "internal secret";');
        $this->proxy = new ScreenshotProxy;
    });

    afterEach(function () {
        $this->proxy->stop();
        $this->target->stop(1);
        File::deleteDirectory($this->targetFolder);
    });

    it('refuses every non-public host, by tunnel or plain request, and reports it', function (string $host) {
        $address = $this->proxy->start();
        $port = $this->targetPort;

        expect(throughProxy($address, "CONNECT {$host}:{$port} HTTP/1.1\r\nHost: {$host}:{$port}\r\n\r\n"))
            ->toStartWith('HTTP/1.1 403')
            ->and(throughProxy($address, "GET http://{$host}:{$port}/ HTTP/1.1\r\nHost: {$host}:{$port}\r\nConnection: close\r\n\r\n"))
            ->toStartWith('HTTP/1.1 403')
            ->and($this->proxy->refusals())->toHaveCount(2)->toContain("{$host}:{$port}")
            ->and($this->target->getErrorOutput())->not->toContain('GET /');
    })->with('non-public hosts');

    it('passes requests to an address the list allows, by tunnel or plain request', function () {
        $address = $this->proxy->start(array_values(array_diff(HostValidator::NON_PUBLIC_SUBNETS, ['127.0.0.0/8'])));
        $host = '127.0.0.1:'.$this->targetPort;

        expect(throughProxy($address, "GET http://{$host}/ HTTP/1.1\r\nHost: {$host}\r\nConnection: close\r\n\r\n"))
            ->toStartWith('HTTP/1.1 200')
            ->toContain('internal secret')
            ->and(throughProxy($address, "CONNECT {$host} HTTP/1.1\r\nHost: {$host}\r\n\r\nGET / HTTP/1.1\r\nHost: {$host}\r\nConnection: close\r\n\r\n"))
            ->toStartWith("HTTP/1.1 200 Connection Established\r\n\r\nHTTP/1.1 200")
            ->toContain('internal secret')
            ->and($this->proxy->refusals())->toBe([]);
    });

    it('tries every address a host resolves to, not only the first', function () {
        // localhost resolves to ::1 as well as 127.0.0.1, and the target listens only on the second.
        $address = $this->proxy->start(array_values(array_diff(HostValidator::NON_PUBLIC_SUBNETS, ['127.0.0.0/8', '::1/128', '::/96'])));
        $host = 'localhost:'.$this->targetPort;

        expect(throughProxy($address, "GET http://{$host}/ HTTP/1.1\r\nHost: {$host}\r\nConnection: close\r\n\r\n"))
            ->toStartWith('HTTP/1.1 200')
            ->toContain('internal secret')
            ->and(throughProxy($address, "CONNECT {$host} HTTP/1.1\r\nHost: {$host}\r\n\r\nGET / HTTP/1.1\r\nHost: {$host}\r\nConnection: close\r\n\r\n"))
            ->toStartWith("HTTP/1.1 200 Connection Established\r\n\r\nHTTP/1.1 200")
            ->toContain('internal secret');
    });

    it('reports a refused page or frame as a document, and anything else not', function () {
        $address = $this->proxy->start();

        throughProxy($address, "GET http://127.0.0.1:1/page HTTP/1.1\r\nHost: 127.0.0.1:1\r\nAccept: text/html,application/xhtml+xml,*/*;q=0.8\r\nConnection: close\r\n\r\n");
        throughProxy($address, "GET http://127.0.0.1:2/pixel.png HTTP/1.1\r\nHost: 127.0.0.1:2\r\nAccept: image/avif,image/webp,*/*;q=0.8\r\nConnection: close\r\n\r\n");
        throughProxy($address, "CONNECT 127.0.0.1:3 HTTP/1.1\r\nHost: 127.0.0.1:3\r\n\r\n");

        expect($this->proxy->refusals())->toBe(['127.0.0.1:1', '127.0.0.1:2', '127.0.0.1:3'])
            ->and($this->proxy->refusedDocuments())->toBe(['127.0.0.1:1']);
    });

    it('stops when asked', function () {
        $address = $this->proxy->start();
        $this->proxy->stop();

        expect(@stream_socket_client('tcp://'.$address, $errno, $error, 1))->toBeFalse();
    });
});
