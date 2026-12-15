<?php

use App\Services\HostValidator;

describe('resolvePublic with an IP literal', function () {
    it('refuses an address that is not on the public internet', function (string $ip) {
        expect((new HostValidator)->resolvePublic($ip))->toBeNull();
    })->with([
        'loopback' => '127.0.0.1',
        'private' => '10.1.2.3',
        'link-local cloud metadata' => '169.254.169.254',
        'shared address space, used by Tailscale' => '100.64.0.1',
        'benchmarking' => '198.18.0.1',
        'documentation' => '192.0.2.10',
        'multicast' => '224.0.0.1',
        'unspecified' => '0.0.0.0',
        'IPv6 loopback' => '[::1]',
        'IPv6 unique local' => 'fd00::1',
        'IPv4-mapped loopback' => '::ffff:127.0.0.1',
        'NAT64 loopback' => '64:ff9b::7f00:1',
        '6to4 loopback' => '2002:7f00:1::',
        'IPv6 documentation' => '2001:db8::1',
        'IPv6 discard' => '100::1',
        'IPv6 multicast' => 'ff02::1',
    ]);

    it('allows a public address', function (string $ip, string $expected) {
        expect((new HostValidator)->resolvePublic($ip))->toBe([$expected]);
    })->with([
        'IPv4' => ['93.184.215.14', '93.184.215.14'],
        'IPv6 in brackets' => ['[2606:4700:4700::1111]', '2606:4700:4700::1111'],
    ]);
});
