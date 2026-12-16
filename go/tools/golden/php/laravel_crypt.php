<?php

// laravel_crypt.json: values exactly as the User model's 'encrypted' and
// 'encrypted:array' casts store them, under a fixed test key, plus payloads
// PHP refuses. go/internal/importer/laravelcrypt must open every stored value
// to PHP's plaintext and refuse every refused one.
//
// The keys are public test vectors written here, never an APP_KEY in use.

declare(strict_types=1);

use App\Models\User;
use Illuminate\Database\Eloquent\Model;
use Illuminate\Encryption\Encrypter;

require_once __DIR__.'/seeded_iv.php';

return function ($app): array {
    $current = 'golden-test-key-not-a-secret-32b';
    $previous = 'golden-previous-key-not-secret!!';
    $unrelated = 'golden-unrelated-key-not-secret!';
    foreach ([$current, $previous, $unrelated] as $k) {
        if (strlen($k) !== 32) {
            throw new RuntimeException('test key is not 32 bytes');
        }
    }

    $encryptions = 0;
    $stored = function (string $key, string $column, mixed $value) use (&$encryptions): string {
        $encryptions++;
        Model::encryptUsing(new Encrypter($key, 'aes-256-cbc'));
        $user = new User;
        $user->setAttribute($column, $value);

        return $user->getAttributes()[$column];
    };

    $secrets = [
        'empty' => '',
        'base32 secret' => 'JBSWY3DPEHPK3PXP',
        'fifteen bytes' => str_repeat('a', 15),
        'sixteen bytes' => str_repeat('b', 16),
        'seventeen bytes' => str_repeat('c', 17),
        'unicode' => "\u{00FC}n\u{00EF}c\u{00F6}d\u{00E9} \u{2713}",
        'long' => str_repeat('0123456789', 100),
    ];
    $lists = [
        'empty list' => [],
        'recovery hashes' => ['$2y$12$abcdefghijklmnopqrstuuJ7pYb5L0nQ4w8lF7r6m2q3c1v9x0zKa', '$2y$12$zyxwvutsrqponmlkjihgfeO3m/aA0b1C2d3E4f5G6h7I8j9K0l1Mm'],
        'slashes and unicode' => ['a/b', "\u{00E9}"],
    ];

    $encrypted = [];
    foreach ($secrets as $name => $value) {
        $encrypted[] = ['name' => $name, 'cast' => 'encrypted', 'key' => 'current',
            'payload' => $stored($current, 'two_factor_secret', $value), 'plaintext_b64' => base64_encode($value)];
    }
    foreach ($lists as $name => $value) {
        $encrypted[] = ['name' => $name, 'cast' => 'encrypted:array', 'key' => 'current',
            'payload' => $stored($current, 'two_factor_recovery_codes', $value),
            'plaintext_b64' => base64_encode(json_encode($value)), 'list' => $value];
    }
    $encrypted[] = ['name' => 'previous key', 'cast' => 'encrypted', 'key' => 'previous',
        'payload' => $stored($previous, 'two_factor_secret', 'OLDSECRET'), 'plaintext_b64' => base64_encode('OLDSECRET')];

    // Payloads PHP's decrypt refuses, with its exception message.
    $source = $stored($current, 'two_factor_secret', 'tamper me');
    $json = json_decode(base64_decode($source), true);
    $variants = [
        'not base64' => '!!!',
        'not json' => base64_encode('not json'),
        'missing mac' => base64_encode(json_encode(['iv' => $json['iv'], 'value' => $json['value']])),
        'wrong mac' => base64_encode(json_encode(array_merge($json, ['mac' => str_repeat('0', 64)]))),
        'upper-case mac' => base64_encode(json_encode(array_merge($json, ['mac' => strtoupper($json['mac'])]))),
        'short iv' => base64_encode(json_encode(array_merge($json, ['iv' => base64_encode('short')]))),
        'aead tag' => base64_encode(json_encode(array_merge($json, ['tag' => base64_encode('tag')]))),
        'unrelated key' => $stored($unrelated, 'two_factor_secret', 'x'),
    ];

    // Payloads whose MAC is valid, so that decryption itself fails: bad
    // PKCS#7 padding, a ciphertext that is not whole blocks, an empty value.
    // The MAC is Encrypter::hash's, over the base64 IV and value text.
    $iv = str_repeat("\x07", 16);
    $macValid = function (string $value) use ($current, $iv): string {
        $ivB64 = base64_encode($iv);

        return base64_encode(json_encode(['iv' => $ivB64, 'value' => $value, 'mac' => hash_hmac('sha256', $ivB64.$value, $current), 'tag' => ''], JSON_UNESCAPED_SLASHES));
    };
    $cbc = fn (string $padded): string => base64_encode(openssl_encrypt($padded, 'aes-256-cbc', $current, OPENSSL_RAW_DATA | OPENSSL_ZERO_PADDING, $iv));
    $variants += [
        'valid mac, pad byte 0' => $macValid($cbc(str_repeat('a', 15)."\x00")),
        'valid mac, pad byte 17' => $macValid($cbc(str_repeat('a', 15)."\x11")),
        'valid mac, inconsistent padding' => $macValid($cbc(str_repeat('a', 13)."\x02\x03\x03")),
        'valid mac, 15-byte ciphertext' => $macValid(base64_encode(str_repeat('x', 15))),
        'valid mac, empty value' => $macValid(''),
    ];
    $encrypter = new Encrypter($current, 'aes-256-cbc', [$previous]);
    $rejected = [];
    foreach ($variants as $name => $payload) {
        try {
            $encrypter->decrypt($payload, false);
            throw new RuntimeException("PHP accepted the {$name} payload");
        } catch (Illuminate\Contracts\Encryption\DecryptException $e) {
            $rejected[] = ['name' => $name, 'payload' => $payload, 'php_result' => $e->getMessage()];
        }
    }

    if (Illuminate\Encryption\seeded_iv_calls() !== $encryptions) {
        throw new RuntimeException('an IV did not come from seeded_iv.php');
    }

    return [
        'keys' => ['current' => $current, 'previous' => $previous, 'unrelated' => $unrelated],
        'encrypted' => $encrypted,
        'rejected' => $rejected,
    ];
};
