<?php

namespace App\Services;

use Symfony\Component\HttpFoundation\IpUtils;

class HostValidator
{
    /** @var array<int, string> Non-public ranges missing from Symfony's list. */
    private const NON_PUBLIC_EXTRA = ['224.0.0.0/4', 'ff00::/8', '100::/64'];

    /**
     * Resolve the host and return its public IP(s), or null if any resolved IP is
     * private, loopback, link-local, or otherwise reserved. Callers should pin the
     * outbound connection to one of the returned IPs to avoid DNS rebinding.
     *
     * @return array<int, string>|null
     */
    public function resolvePublic(string $host): ?array
    {
        $host = trim($host, '[]');

        if ($host === '') {
            return null;
        }

        if (filter_var($host, FILTER_VALIDATE_IP)) {
            return $this->isPublicIp($host) ? [$host] : null;
        }

        $ips = $this->resolve($host);

        if ($ips === []) {
            return null;
        }

        foreach ($ips as $ip) {
            if (! $this->isPublicIp($ip)) {
                return null;
            }
        }

        return $ips;
    }

    /**
     * Whether a URL with this host needs `CURLOPT_RESOLVE` pinning. Returns
     * false for IP-literal hosts: cURL does no DNS lookup for those, so there
     * is nothing to rebind, and passing a `--resolve` entry that contains an
     * IPv6 literal in the host position is rejected by cURL anyway.
     */
    public static function shouldPinDns(string $host): bool
    {
        return ! filter_var(trim($host, '[]'), FILTER_VALIDATE_IP);
    }

    /**
     * Format `CURLOPT_RESOLVE` entries pinning the given `host:port` to the
     * given IPs. Only call for non-IP hostnames — see {@see shouldPinDns()}.
     *
     * @param  array<int, string>  $ips
     * @return array<int, string>
     */
    public static function curlResolveEntries(string $host, int $port, array $ips): array
    {
        return array_map(
            fn (string $ip) => sprintf('%s:%d:%s', $host, $port, $ip),
            $ips,
        );
    }

    /**
     * Every subnet that is not on the public internet. PHP's own private and
     * reserved flags miss shared address space (100.64.0.0/10, which Tailscale
     * uses), benchmarking and documentation ranges, and IPv4 embedded in
     * NAT64, 6to4 or mapped addresses; Symfony's list covers those, and
     * multicast and the IPv6 discard prefix are added. The screenshot proxy
     * refuses the same list.
     *
     * @return array<int, string>
     */
    public static function nonPublicSubnets(): array
    {
        return [...IpUtils::PRIVATE_SUBNETS, ...self::NON_PUBLIC_EXTRA];
    }

    private function isPublicIp(string $ip): bool
    {
        return filter_var($ip, FILTER_VALIDATE_IP, FILTER_FLAG_NO_PRIV_RANGE | FILTER_FLAG_NO_RES_RANGE) !== false
            && ! IpUtils::checkIp($ip, self::nonPublicSubnets());
    }

    /**
     * @return array<int, string>
     */
    private function resolve(string $host): array
    {
        $ipv4 = @gethostbynamel($host) ?: [];

        $ipv6Records = @dns_get_record($host, DNS_AAAA) ?: [];
        $ipv6 = array_values(array_filter(array_column($ipv6Records, 'ipv6')));

        return array_merge($ipv4, $ipv6);
    }
}
