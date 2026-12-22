<?php

// hostvalidator_ips.json: which addresses HostValidator calls public, for
// go/internal/netguard. "answers" is the check a looked-up address gets
// (isPublicIp), over the edges of every refused subnet; "literals" is
// resolvePublic for hosts that are addresses already, which look nothing up.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\HostValidator;

return golden_script(function (): array {
    $subnets = HostValidator::NON_PUBLIC_SUBNETS;

    // The address one step before or after, or null past either end.
    $step = function (string $bytes, int $by): ?string {
        for ($i = strlen($bytes) - 1; $i >= 0; $i--) {
            $n = ord($bytes[$i]) + $by;
            $bytes[$i] = chr(($n + 256) % 256);
            if ($n >= 0 && $n <= 255) {
                return $bytes;
            }
        }

        return null;
    };

    $addresses = [];
    foreach ($subnets as $subnet) {
        [$base, $bits] = explode('/', $subnet);
        $first = inet_pton($base);
        $last = $first;
        for ($i = (int) $bits; $i < strlen($first) * 8; $i++) {
            $last[intdiv($i, 8)] = chr(ord($last[intdiv($i, 8)]) | (0x80 >> ($i % 8)));
        }
        foreach ([$step($first, -1), $first, $last, $step($last, 1)] as $bytes) {
            if ($bytes !== null) {
                $addresses[] = inet_ntop($bytes);
            }
        }
    }
    foreach (['1.1.1.1', '8.8.8.8', '93.184.215.14', '192.0.1.1', '2606:4700:4700::1111', '2a00:1450:4001::1'] as $ip) {
        $addresses[] = $ip;
    }
    foreach (['127.0.0.1', '10.0.0.1', '93.184.215.14', '192.0.0.192'] as $ip) {
        $addresses[] = "::ffff:{$ip}";
        $addresses[] = "::ffff:0:{$ip}";
        $addresses[] = "64:ff9b::{$ip}";
    }
    $addresses = array_values(array_unique($addresses));

    $isPublic = new ReflectionMethod(HostValidator::class, 'isPublicIp');
    $validator = new HostValidator;
    $answers = array_map(
        fn (string $ip): array => ['address' => $ip, 'public' => $isPublic->invoke($validator, $ip)],
        $addresses,
    );

    $hosts = [
        '', '[]', '[', '127.0.0.1', '[127.0.0.1]', '93.184.215.14', '[93.184.215.14]', '0.0.0.0', '255.255.255.255',
        '::', '::1', '[::1]', '[[::1]]', '::1]', '[::ffff:127.0.0.1]', '::FFFF:7F00:1', '2606:4700:4700::1111',
        '[2606:4700:4700::1111]', '2606:4700:4700:0:0:0:0:1111', '[fd00::1]', '169.254.169.254', '100.100.100.100',
    ];
    $literals = [];
    foreach ($hosts as $host) {
        $trimmed = trim($host, '[]');
        if ($trimmed !== '' && filter_var($trimmed, FILTER_VALIDATE_IP) === false) {
            throw new RuntimeException("{$host} is not an address: it would be looked up");
        }
        $literals[] = ['host' => $host, 'result' => $validator->resolvePublic($host)];
    }

    return ['subnets' => $subnets, 'answers' => $answers, 'literals' => $literals];
});
