<?php

namespace App\Services;

use GuzzleHttp\Psr7\FnStream;
use GuzzleHttp\Psr7\Utils;
use Illuminate\Http\Client\PendingRequest;
use Illuminate\Support\Facades\Http;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\StreamInterface;

/**
 * Outbound HTTP to a URL a user supplied. Only public hosts are reached.
 */
class PublicHttpClient
{
    /** The longest response body read */
    public const MAX_BODY_BYTES = 5 * 1024 * 1024;

    public function __construct(private HostValidator $hostValidator) {}

    /**
     * A request whose every hop, the first and each redirect it follows, is
     * checked just before cURL connects: the host must resolve only to public
     * addresses, and the connection is pinned to the addresses checked, so a
     * DNS answer that changes in between can't lead inside. Laravel puts this
     * middleware inside Guzzle's redirect handling, so it sees every hop, and
     * after the caller's options, so a caller can't switch it off. Any proxy,
     * including one from the environment, is turned off: a proxy would
     * resolve the host itself. So is 'stream': Guzzle would use PHP's stream
     * handler, which ignores both the pinned addresses and the cap.
     *
     * A response body longer than $maxBodyBytes, counted as it is read (after
     * decompression, whatever Content-Length says), throws
     * ResponseTooLargeException. Every hop is counted on its own.
     */
    public function request(int $maxBodyBytes = self::MAX_BODY_BYTES): PendingRequest
    {
        return Http::withMiddleware(fn (callable $handler): callable => function (RequestInterface $request, array $options) use ($handler, $maxBodyBytes) {
            [$host, $port, $ips] = $this->assertPublic((string) $request->getUri());

            unset($options['stream']);
            $options['proxy'] = '';
            $options['curl'][CURLOPT_PROXY] = '';
            if (HostValidator::shouldPinDns($host)) {
                $options['curl'][CURLOPT_RESOLVE] = [HostValidator::curlResolveEntry($host, $port, $ips)];
            }

            $options['sink'] = $this->cappedBody($maxBodyBytes);

            return $handler($request, $options);
        });
    }

    /**
     * A temporary stream that refuses the write that would take it past $limit
     * bytes. Guzzle's cURL handler passes that exception through unwrapped.
     */
    private function cappedBody(int $limit): StreamInterface
    {
        $body = Utils::streamFor();
        $length = 0;

        return FnStream::decorate($body, [
            'write' => function (string $chunk) use ($body, $limit, &$length): int {
                $length += strlen($chunk);

                if ($length > $limit) {
                    throw new ResponseTooLargeException("The response body is larger than {$limit} bytes");
                }

                return $body->write($chunk);
            },
        ]);
    }

    /**
     * Check that a URL is http(s) on a host that resolves only to public addresses.
     *
     * @return array{0: string, 1: int, 2: array<int, string>} the host, the port and the addresses it resolves to
     *
     * @throws NonPublicUrlException
     */
    public function assertPublic(string $url): array
    {
        $parts = parse_url($url);
        $host = $parts['host'] ?? null;
        $scheme = strtolower($parts['scheme'] ?? '');

        if (! is_string($host) || ! in_array($scheme, ['http', 'https'], true)) {
            throw new NonPublicUrlException('Not an http(s) URL with a host');
        }

        // cURL reads a leading "-" or "+" in a CURLOPT_RESOLVE entry as an
        // instruction, not as part of the name, so such a host is never pinned.
        if (str_starts_with($host, '-') || str_starts_with($host, '+')) {
            throw new NonPublicUrlException("{$host} cannot be pinned");
        }

        $ips = $this->hostValidator->resolvePublic($host);
        if ($ips === null) {
            throw new NonPublicUrlException("{$host} is not a public host");
        }

        return [$host, $parts['port'] ?? ($scheme === 'https' ? 443 : 80), $ips];
    }
}
