<?php

namespace App\Services;

use Symfony\Component\HttpFoundation\IpUtils;

class HostValidator
{
    /**
     * Every subnet that is not on the public internet. PHP's own private and
     * reserved flags miss shared address space (100.64.0.0/10, which Tailscale
     * uses), benchmarking and documentation ranges, and IPv4 embedded in
     * NAT64, 6to4 or mapped addresses, and what they refuse depends on how an
     * address is written. Symfony's list covers those. Added:
     * multicast, the IPv6 discard prefix, IPv4-translated addresses, IETF
     * protocol assignments (where one cloud serves its metadata), the second
     * documentation prefix and segment routing identifiers. This list alone
     * decides, so the screenshot proxy, which is given it, applies the same rule.
     *
     * @var array<int, string>
     */
    public const NON_PUBLIC_SUBNETS = [
        ...IpUtils::PRIVATE_SUBNETS,
        '224.0.0.0/4',
        'ff00::/8',
        '100::/64',
        '::ffff:0:0:0/96',
        '192.0.0.0/24',
        '3fff::/20',
        '5f00::/16',
    ];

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
     * The `CURLOPT_RESOLVE` entry pinning the given `host:port` to the given
     * IPs. One entry lists them all, so cURL tries each in turn: separate
     * entries for one host replace each other, which left only the last
     * address, often an IPv6 one a server without IPv6 can't reach. Only call
     * for non-IP hostnames, see {@see shouldPinDns()}.
     *
     * @param  array<int, string>  $ips
     */
    public static function curlResolveEntry(string $host, int $port, array $ips): string
    {
        $addresses = array_map(
            fn (string $ip): string => str_contains($ip, ':') ? "[{$ip}]" : $ip,
            $ips,
        );

        return sprintf('%s:%d:%s', $host, $port, implode(',', $addresses));
    }

    private function isPublicIp(string $ip): bool
    {
        return filter_var($ip, FILTER_VALIDATE_IP) !== false
            && ! IpUtils::checkIp($ip, self::NON_PUBLIC_SUBNETS);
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
