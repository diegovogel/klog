<?php

/*
 * Hosts on no public network, written as they appear in a URL. Run against
 * both HostValidator and the screenshot proxy, so the two can't disagree.
 */
dataset('non-public hosts', [
    'loopback' => '127.0.0.1',
    'localhost' => 'localhost',
    'private' => '10.1.2.3',
    'link-local cloud metadata' => '169.254.169.254',
    'shared address space, used by Tailscale' => '100.64.0.1',
    'benchmarking' => '198.18.0.1',
    'documentation' => '192.0.2.10',
    'multicast' => '224.0.0.1',
    'unspecified' => '0.0.0.0',
    'IPv6 loopback' => '[::1]',
    'IPv6 unique local' => '[fd00::1]',
    'IPv4-mapped loopback' => '[::ffff:127.0.0.1]',
    'IPv4-mapped loopback in hex' => '[::ffff:7f00:1]',
    'IPv4-translated loopback' => '[::ffff:0:7f00:1]',
    'NAT64 loopback' => '[64:ff9b::7f00:1]',
    '6to4 loopback' => '[2002:7f00:1::]',
    'IPv6 documentation' => '[2001:db8::1]',
    'IPv6 discard' => '[100::1]',
    'IPv6 multicast' => '[ff02::1]',
    'IETF protocol assignments, used for cloud metadata' => '192.0.0.192',
    'IPv6 documentation, the second prefix' => '[3fff::1]',
    'IPv6 segment routing' => '[5f00::1]',
]);
