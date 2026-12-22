<?php

namespace App\Http\Controllers;

use App\Http\Requests\CheckUrlRequest;
use App\Services\PublicHttpClient;
use App\Services\WebClippingContentService;
use Illuminate\Http\Client\PendingRequest;
use Illuminate\Http\JsonResponse;
use Psr\Http\Message\ResponseInterface;
use RuntimeException;

class UrlCheckController extends Controller
{
    private const TIMEOUT = 5;

    private const CONNECT_TIMEOUT = 3;

    /** @var array<int, int> Status codes that indicate authentication is required. */
    private const AUTH_STATUSES = [401, 403, 407];

    /** @var array<int, int> Status codes worth retrying with GET when HEAD is unsupported. */
    private const RETRY_WITH_GET = [405, 501];

    public function __construct(private PublicHttpClient $client) {}

    public function check(CheckUrlRequest $request): JsonResponse
    {
        try {
            $status = $this->probe($request->validated('url'));
        } catch (\Throwable) {
            return $this->result(0, 'unreachable');
        }

        if ($status >= 200 && $status < 300) {
            return $this->result($status, null);
        }

        return $this->result(
            $status,
            in_array($status, self::AUTH_STATUSES, true) ? 'auth' : 'unreachable',
        );
    }

    private function result(int $status, ?string $reason): JsonResponse
    {
        return response()->json([
            'ok' => $reason === null,
            'status' => $status,
            'reason' => $reason,
        ]);
    }

    private function probe(string $url): int
    {
        // The GET below reads a redirect's body: cap it, as the content fetch does.
        $client = $this->client->request(WebClippingContentService::MAX_BODY_BYTES)
            ->timeout(self::TIMEOUT)
            ->connectTimeout(self::CONNECT_TIMEOUT)
            ->withUserAgent('Klog/1.0 (URL check)');
        $status = $client->head($url)->status();

        if (in_array($status, self::RETRY_WITH_GET, true)) {
            return $this->getStatus($client->withHeaders(['Range' => 'bytes=0-0']), $url);
        }

        return $status;
    }

    /**
     * The status of a GET, taken from the response headers, so the final body
     * is never downloaded. Not 'stream' => true: that sends the request through
     * PHP's stream handler, which ignores the address PublicHttpClient pins.
     */
    private function getStatus(PendingRequest $client, string $url): int
    {
        $status = null;

        try {
            return $client
                ->withOptions(['on_headers' => function (ResponseInterface $response) use (&$status): void {
                    $code = $response->getStatusCode();

                    // An interim response, or a redirect still to be followed.
                    if ($code < 200 || ($code >= 300 && $code < 400 && $response->hasHeader('Location'))) {
                        return;
                    }

                    $status = $code;

                    throw new RuntimeException('The status is all the check needs');
                }])
                ->get($url)
                ->status();
        } catch (\Throwable $e) {
            return $status ?? throw $e;
        }
    }
}
