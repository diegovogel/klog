<?php

namespace App\Http;

use Illuminate\Routing\UrlGenerator;

/**
 * Laravel's URL generator, except that `previous()` (and so `back()`, `redirect()->back()`
 * and the redirect after a failed validation) trusts the `Referer` only when it has the
 * request's own origin. Otherwise any site linking to a form could make the app redirect
 * to it. Bound as `url` in AppServiceProvider.
 */
class SameOriginUrlGenerator extends UrlGenerator
{
    /**
     * Get the URL for the previous request: a same-origin `Referer`, else the session's
     * previous URL, else the fallback, else the root.
     *
     * @param  mixed  $fallback
     * @return string
     */
    public function previous($fallback = false)
    {
        $referrer = $this->request->headers->get('referer');

        $url = $referrer && $this->isSameOrigin($referrer)
            ? $this->to($referrer)
            : $this->getPreviousUrlFromSession();

        if ($url) {
            return $url;
        } elseif ($fallback) {
            return $this->to($fallback);
        }

        return $this->to('/');
    }

    /**
     * Whether an absolute http(s) URL has the request's scheme, host and port.
     *
     * A URL with userinfo, a backslash, whitespace or a control character is never
     * same origin: `parse_url` and browsers disagree on where such a host ends
     * (`http://evil.example\@klog.test/` is klog.test to the one, evil.example to
     * the other), and the URL is sent back as is in `Location`.
     */
    public function isSameOrigin(string $url): bool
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

        return $scheme === $this->request->getScheme()
            && strtolower($parts['host']) === $this->request->getHost()
            && $port === (int) $this->request->getPort();
    }
}
