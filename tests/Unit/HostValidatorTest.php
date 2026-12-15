<?php

use App\Services\HostValidator;

describe('resolvePublic', function () {
    it('refuses an address that is not on the public internet', function (string $host) {
        expect((new HostValidator)->resolvePublic($host))->toBeNull();
    })->with('non-public hosts');

    it('allows a public address', function (string $ip, string $expected) {
        expect((new HostValidator)->resolvePublic($ip))->toBe([$expected]);
    })->with([
        'IPv4' => ['93.184.215.14', '93.184.215.14'],
        'IPv6 in brackets' => ['[2606:4700:4700::1111]', '2606:4700:4700::1111'],
    ]);
});
