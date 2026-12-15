<?php

namespace App\Http;

/**
 * The `Host` field of Go's `net/url.Parse` (Go 1.27 rules, `urlstrictcolons` on), so the
 * CSRF middleware compares an `Origin` header with the `Host` header exactly as Go's
 * `http.CrossOriginProtection` does: host and port as written, percent-decoded, no case
 * folding, no default port. Only what decides that field, or a parse error, is ported.
 */
class GoUrl
{
    /**
     * ASCII bytes Go allows unescaped in a host (`shouldEscape(c, encodeHost)` is false).
     */
    private const HOST_SAFE_BYTES = '!$&\'()*+,;=:[]<>"-_.~';

    /**
     * The host (with any port) Go's `url.Parse` returns for the URL, or null when it returns an error.
     */
    public static function host(string $rawUrl): ?string
    {
        [$url, $fragment] = array_pad(explode('#', $rawUrl, 2), 2, '');

        if (preg_match('/[\x00-\x1F\x7F]/', $url) === 1) {
            return null;
        }

        if ($url === '*') {
            return self::validFragment($fragment) ? '' : null;
        }

        $scheme = self::scheme($url, $rest);

        if ($scheme === null) {
            return null;
        }

        if (str_ends_with($rest, '?') && substr_count($rest, '?') === 1) {
            $rest = substr($rest, 0, -1);
        } else {
            $rest = explode('?', $rest, 2)[0];
        }

        $host = '';

        if (! str_starts_with($rest, '/')) {
            if ($scheme !== '') {
                return self::validFragment($fragment) ? '' : null;
            }

            if (str_contains(explode('/', $rest, 2)[0], ':')) {
                return null;
            }
        }

        if (($scheme !== '' || ! str_starts_with($rest, '///')) && str_starts_with($rest, '//')) {
            $authority = substr($rest, 2);
            $slash = strpos($authority, '/');
            $rest = $slash === false ? '' : substr($authority, $slash);
            $authority = $slash === false ? $authority : substr($authority, 0, $slash);

            $host = self::authorityHost($scheme, $authority);

            if ($host === null) {
                return null;
            }
        }

        if (self::unescape($rest, 'other') === null || ! self::validFragment($fragment)) {
            return null;
        }

        return $host;
    }

    /**
     * Go's `getScheme`: the lowercased scheme ('' when there is none) and the rest in `$rest`, or null on error.
     */
    private static function scheme(string $url, ?string &$rest): ?string
    {
        $rest = $url;

        for ($i = 0, $length = strlen($url); $i < $length; $i++) {
            $c = $url[$i];

            if (ctype_alpha($c)) {
                continue;
            }

            if (ctype_digit($c) || $c === '+' || $c === '-' || $c === '.') {
                if ($i === 0) {
                    return '';
                }

                continue;
            }

            if ($c === ':') {
                if ($i === 0) {
                    return null;
                }

                $rest = substr($url, $i + 1);

                return strtolower(substr($url, 0, $i));
            }

            return '';
        }

        return '';
    }

    /**
     * Go's `parseAuthority`, returning only the host, or null on error.
     */
    private static function authorityHost(string $scheme, string $authority): ?string
    {
        $at = strrpos($authority, '@');
        $host = self::parseHost($scheme, $at === false ? $authority : substr($authority, $at + 1));

        if ($host === null || $at === false) {
            return $host;
        }

        $userinfo = substr($authority, 0, $at);

        if (preg_match('/^[A-Za-z0-9\-._:~!$&\'()*+,;=%@]*$/', $userinfo) !== 1) {
            return null;
        }

        foreach (explode(':', $userinfo, 2) as $part) {
            if (self::unescape($part, 'other') === null) {
                return null;
            }
        }

        return $host;
    }

    /**
     * Go's `parseHost`, or null on error.
     */
    private static function parseHost(string $scheme, string $host): ?string
    {
        $openBracket = strrpos($host, '[');

        if ($openBracket !== false && $openBracket > 0) {
            return null;
        }

        if ($openBracket === 0) {
            $closeBracket = strrpos($host, ']');

            if ($closeBracket === false) {
                return null;
            }

            $colonPort = substr($host, $closeBracket + 1);

            if (! self::validOptionalPort($colonPort)) {
                return null;
            }

            $hostname = substr($host, 1, $closeBracket - 1);
            $zoneAt = strpos($hostname, '%25');

            if ($zoneAt === false) {
                $address = self::unescape($hostname, 'host');
                $zone = '';
            } else {
                $address = self::unescape(substr($hostname, 0, $zoneAt), 'host');
                $zone = self::unescape(substr($hostname, $zoneAt), 'zone');
            }

            if ($address === null || $zone === null || ! self::isIpv6Literal($address, $zone)) {
                return null;
            }

            return '['.$address.$zone.']'.$colonPort;
        }

        $colon = strpos($host, ':');

        if ($colon !== false) {
            $lastColon = strrpos($host, ':');

            if ($lastColon !== $colon && $scheme !== 'http' && $scheme !== 'https') {
                $colon = $lastColon;
            }

            if (! self::validOptionalPort(substr($host, $colon))) {
                return null;
            }
        }

        return self::unescape($host, 'host');
    }

    /**
     * Whether Go's `netip.ParseAddr` accepts the bracketed address (with its zone, `%` included) as IPv6.
     */
    private static function isIpv6Literal(string $address, string $zone): bool
    {
        if ($zone === '%') {
            return false;
        }

        return filter_var($address, FILTER_VALIDATE_IP, FILTER_FLAG_IPV6) !== false;
    }

    /**
     * Go's `validOptionalPort`: empty, or a colon followed by digits only.
     */
    private static function validOptionalPort(string $port): bool
    {
        return $port === '' || preg_match('/^:[0-9]*$/', $port) === 1;
    }

    /**
     * Whether Go's `setFragment` accepts the fragment.
     */
    private static function validFragment(string $fragment): bool
    {
        return self::unescape($fragment, 'other') !== null;
    }

    /**
     * Go's `unescape` in host, zone or any other mode, or null on error.
     */
    private static function unescape(string $value, string $mode): ?string
    {
        $length = strlen($value);

        for ($i = 0; $i < $length; $i++) {
            $c = $value[$i];

            if ($c === '%') {
                if ($i + 2 >= $length || ! ctype_xdigit($value[$i + 1]) || ! ctype_xdigit($value[$i + 2])) {
                    return null;
                }

                $escape = substr($value, $i, 3);

                if ($mode === 'host' && hexdec($value[$i + 1]) < 8 && $escape !== '%25') {
                    return null;
                }

                if ($mode === 'zone') {
                    $byte = chr((int) hexdec(substr($value, $i + 1, 2)));

                    if ($escape !== '%25' && $byte !== ' ' && ! self::isHostSafe($byte)) {
                        return null;
                    }
                }

                $i += 2;

                continue;
            }

            if (($mode === 'host' || $mode === 'zone') && ord($c) < 0x80 && ! self::isHostSafe($c)) {
                return null;
            }
        }

        return rawurldecode($value);
    }

    /**
     * Whether Go leaves the byte unescaped in a host.
     */
    private static function isHostSafe(string $byte): bool
    {
        return ctype_alnum($byte) || str_contains(self::HOST_SAFE_BYTES, $byte);
    }
}
