<?php

namespace App\Services;

use Closure;
use GuzzleHttp\Psr7\Uri;
use GuzzleHttp\Psr7\UriResolver;
use Illuminate\Http\Client\PendingRequest;
use Illuminate\Http\Client\Response;
use Illuminate\Support\Facades\Http;
use RuntimeException;

/**
 * Outbound HTTP to a URL a user supplied. Only public hosts are reached: each
 * hop's host is resolved and checked, and the connection is pinned to the
 * checked IPs, so a redirect or a DNS answer that changes between the check
 * and the connection can't lead to a private, loopback or link-local address.
 */
class PublicHttpClient
{
    private const MAX_REDIRECTS = 5;

    public function __construct(private HostValidator $hostValidator) {}

    /**
     * Send one request per hop with $send, following redirects by hand.
     * Guzzle's own allow_redirects can only check a hop's host in a callback,
     * which leaves a DNS rebinding window before cURL connects.
     *
     * @param  Closure(PendingRequest, string): Response  $send  sends the request for one hop's URL
     *
     * @throws NonPublicUrlException when a hop's URL is not http(s) on a public host
     * @throws RuntimeException after too many redirects
     */
    public function follow(string $url, Closure $send): Response
    {
        $current = $url;

        for ($hop = 0; $hop <= self::MAX_REDIRECTS; $hop++) {
            $response = $send($this->clientFor($current), $current);
            $status = $response->status();
            $location = $response->header('Location');

            if ($status < 300 || $status >= 400 || $location === '') {
                return $response;
            }

            $current = (string) UriResolver::resolve(new Uri($current), new Uri($location));
        }

        throw new RuntimeException('Too many redirects');
    }

    private function clientFor(string $url): PendingRequest
    {
        $parts = parse_url($url);
        $host = $parts['host'] ?? null;
        $scheme = strtolower($parts['scheme'] ?? '');

        if (! is_string($host) || ! in_array($scheme, ['http', 'https'], true)) {
            throw new NonPublicUrlException('Not an http(s) URL with a host');
        }

        $ips = $this->hostValidator->resolvePublic($host);
        if ($ips === null) {
            throw new NonPublicUrlException("{$host} is not a public host");
        }

        $options = ['allow_redirects' => false];

        if (HostValidator::shouldPinDns($host)) {
            $port = $parts['port'] ?? ($scheme === 'https' ? 443 : 80);
            $options['curl'] = [
                CURLOPT_RESOLVE => HostValidator::curlResolveEntries($host, $port, $ips),
            ];
        }

        return Http::withOptions($options);
    }
}
