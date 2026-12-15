<?php

namespace App\Http\Middleware;

use Closure;
use Illuminate\Http\Request;
use Symfony\Component\HttpFoundation\Response;

/**
 * Drop a `Referer` header that does not have the request's own origin, so `previous()`
 * (and so `back()`, `redirect()->back()` and the redirect after a failed validation)
 * falls back to the session's previous URL, else the fallback, else the root. Otherwise
 * any site linking to a form could make the app redirect to it. Nothing else in the app
 * reads the `Referer`. It runs as global middleware, after TrustProxies, so the request's
 * scheme, host and port are final.
 */
class DropForeignReferer
{
    /**
     * Handle an incoming request.
     *
     * @param  Closure(Request): (Response)  $next
     */
    public function handle(Request $request, Closure $next): Response
    {
        $referer = $request->headers->get('referer');

        if ($referer !== null && ! $this->isSameOrigin($request, $referer)) {
            $request->headers->remove('referer');
        }

        return $next($request);
    }

    /**
     * Whether an absolute http(s) URL has the request's scheme, host and port.
     *
     * A URL with userinfo, a backslash, whitespace or a control character is never
     * same origin: `parse_url` and browsers disagree on where such a host ends
     * (`http://evil.example\@klog.test/` is klog.test to the one, evil.example to
     * the other), and the URL is sent back as is in `Location`.
     */
    private function isSameOrigin(Request $request, string $url): bool
    {
        if (preg_match('/[\\\\\x00-\x20\x7F]/', $url) === 1) {
            return false;
        }

        $parts = parse_url($url);

        if (! is_array($parts) || ! isset($parts['scheme'], $parts['host']) || isset($parts['user']) || isset($parts['pass'])) {
            return false;
        }

        $scheme = strtolower($parts['scheme']);

        if (! in_array($scheme, ['http', 'https'], true)) {
            return false;
        }

        $port = $parts['port'] ?? ($scheme === 'https' ? 443 : 80);

        return $scheme === $request->getScheme()
            && strtolower($parts['host']) === $request->getHost()
            && $port === (int) $request->getPort();
    }
}
