<?php

namespace App\Http\Middleware;

use App\Http\GoUrl;
use Closure;
use Illuminate\Foundation\Http\Middleware\ValidateCsrfToken as BaseValidateCsrfToken;
use Illuminate\Http\Request;
use Illuminate\Session\TokenMismatchException;

/**
 * Laravel's CSRF middleware plus the header check of Go's `http.CrossOriginProtection`,
 * so a cross-origin request carrying a valid token is refused too.
 *
 * An unsafe request fails when `Sec-Fetch-Site` is present and neither `same-origin`
 * nor `none`, or, without `Sec-Fetch-Site`, when `Origin` is present and its host
 * (as Go's `url.Parse` reads it) is not the raw `Host` header. Either failure is
 * forgiven when `Origin` is exactly APP_URL's origin, Go's one trusted origin. A
 * request with neither header passes to the token check. Unlike the token check,
 * the header check also runs under unit tests.
 *
 * The token is read from `_token` and `X-CSRF-TOKEN` only, and no `XSRF-TOKEN`
 * cookie is set: nothing in the app uses that cookie or `X-XSRF-TOKEN`.
 */
class ValidateCsrfToken extends BaseValidateCsrfToken
{
    /**
     * Indicates whether the XSRF-TOKEN cookie should be set on the response.
     *
     * @var bool
     */
    protected $addHttpCookie = false;

    /**
     * Handle an incoming request.
     *
     * @param  Request  $request
     * @return mixed
     *
     * @throws TokenMismatchException
     */
    public function handle($request, Closure $next)
    {
        if (! $this->isReading($request) && ! $this->inExceptArray($request) && $this->isCrossOrigin($request)) {
            throw new TokenMismatchException('CSRF token mismatch.');
        }

        return parent::handle($request, $next);
    }

    /**
     * Get the CSRF token from the request: the `_token` input, else the `X-CSRF-TOKEN` header.
     *
     * @param  Request  $request
     * @return string|null
     */
    protected function getTokenFromRequest($request)
    {
        return $request->input('_token') ?: $request->header('X-CSRF-TOKEN');
    }

    /**
     * Whether the headers show a cross-origin browser request (Go's `CrossOriginProtection::Check`).
     */
    protected function isCrossOrigin(Request $request): bool
    {
        $origin = (string) $request->headers->get('Origin', '');

        switch ((string) $request->headers->get('Sec-Fetch-Site', '')) {
            case '':
                break;
            case 'same-origin':
            case 'none':
                return false;
            default:
                return ! $this->isTrustedOrigin($origin);
        }

        if ($origin === '') {
            return false;
        }

        if (GoUrl::host($origin) === (string) $request->headers->get('Host', '')) {
            return false;
        }

        return ! $this->isTrustedOrigin($origin);
    }

    /**
     * Whether the `Origin` header is exactly APP_URL's origin (`scheme://host[:port]`).
     */
    protected function isTrustedOrigin(string $origin): bool
    {
        if ($origin === '') {
            return false;
        }

        $parts = parse_url((string) config('app.url'));

        if (! is_array($parts) || ! isset($parts['scheme'], $parts['host'])) {
            return false;
        }

        $appOrigin = strtolower($parts['scheme']).'://'.strtolower($parts['host'])
            .(isset($parts['port']) ? ':'.$parts['port'] : '');

        return $origin === $appOrigin;
    }
}
