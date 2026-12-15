<?php

// Shared helpers for the golden scripts of go/internal/sanitize
// (sanitizer.php, extractor.php, strip_tags.php, index_text.php,
// entities.php). Each script returns a closure that computes its data, as
// boot.php expects; `go run ./tools/golden` runs it like any generator, and
// generators.go lists the files each one depends on.
//
// The runner starts PHP with a raised backtrack limit, which keeps PCRE's
// resource limit out of the contract: with the default, three corpus pages
// make preg_replace() return null, which the Go port (RE2, no such limit)
// does not copy (plan, "Spike results").
//
// Strings in these goldens are a JSON string when they are valid UTF-8 and
// at most GOLDEN_INLINE_MAX bytes, {"b64": ...} when they are not valid
// UTF-8, and {"deflate": ..., "len": ..., "sha256": ...} (raw DEFLATE,
// base64) when longer. null is PHP's null.

declare(strict_types=1);

const GOLDEN_INLINE_MAX = 4096;

const GOLDEN_BACKTRACK_LIMIT = 1000000000;

/**
 * The closure boot.php runs: it refuses a PHP that would give other data,
 * and turns every warning into an exception.
 *
 * @param  Closure(): array<string, mixed>  $data
 */
function golden_script(Closure $data): Closure
{
    return function ($app) use ($data): array {
        if ((int) ini_get('pcre.backtrack_limit') < GOLDEN_BACKTRACK_LIMIT) {
            throw new RuntimeException('run with php -d pcre.backtrack_limit='.GOLDEN_BACKTRACK_LIMIT);
        }
        if (setlocale(LC_CTYPE, '0') !== 'C') {
            throw new RuntimeException('LC_CTYPE must be C');
        }
        ini_set('memory_limit', '4G');
        set_error_handler(function (int $no, string $message, string $file, int $line): bool {
            throw new ErrorException($message, 0, $no, $file, $line);
        });
        try {
            return $data();
        } finally {
            restore_error_handler();
        }
    };
}

/**
 * One golden string, encoded as described in the header.
 */
function golden_str(?string $s): string|array|null
{
    if ($s === null) {
        return null;
    }
    if (strlen($s) > GOLDEN_INLINE_MAX) {
        return ['deflate' => base64_encode(gzdeflate($s, 9)), 'len' => strlen($s), 'sha256' => hash('sha256', $s)];
    }
    if (preg_match('//u', $s) === 1) {
        return $s;
    }

    return ['b64' => base64_encode($s)];
}

/**
 * Code points as [first, last] ranges, for a set given in ascending order.
 *
 * @param  iterable<int>  $points
 * @return list<array{int, int}>
 */
function golden_ranges(iterable $points): array
{
    $ranges = [];
    foreach ($points as $p) {
        $last = array_key_last($ranges);
        if ($last !== null && $ranges[$last][1] === $p - 1) {
            $ranges[$last][1] = $p;
        } else {
            $ranges[] = [$p, $p];
        }
    }

    return $ranges;
}
