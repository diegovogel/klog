<?php

// strip_tags.json: strip_tags() with the two allow-lists the app passes
// (HtmlSanitizer's, built from its ALLOWED keys as sanitize() builds it, and
// WebClippingContentService::ALLOWED_TAGS, passed as the array the app passes
// and recorded as the equivalent allow string) over the HTML corpus and the
// seeded sets. not_idempotent lists the cases where strip_tags(strip_tags(x))
// differs from strip_tags(x); FuzzStripTags asserts idempotence, which PHP
// shows only while that list is empty.

declare(strict_types=1);

require_once __DIR__.'/lib.php';
require_once __DIR__.'/html_fuzz.php';


return golden_script(function (): array {
    $memoryAllow = implode('', array_map(
        fn (string $tag) => "<{$tag}>",
        array_keys((new ReflectionClassConstant(App\Services\HtmlSanitizer::class, 'ALLOWED'))->getValue()),
    ));
    $clippingTags = App\Services\WebClippingContentService::ALLOWED_TAGS;
    $clippingAllow = '<'.implode('><', $clippingTags).'>';

    $notIdempotent = [];
    $run = function (string $id, string $in) use ($memoryAllow, $clippingTags, &$notIdempotent): array {
        $memory = strip_tags($in, $memoryAllow);
        $clipping = strip_tags($in, $clippingTags);
        if (strip_tags($memory, $memoryAllow) !== $memory || strip_tags($clipping, $clippingTags) !== $clipping) {
            $notIdempotent[] = $id;
        }

        return [golden_str($memory), golden_str($clipping)];
    };

    $inputs = html_inputs();
    // A comment opened inside a tag's nested "<" closes it with the depth
    // still above 0, so the next ">" in the text is dropped.
    $inputs['hand'][] = ['depth-after-comment', 'strip', '<<!-- a --> b > c > d'];
    $inputs['hand'][] = ['uppercase-z', 'strip', '<Z>a</Z><BR/>'];
    $data = [
        'memory_allow' => $memoryAllow,
        'clipping_allow' => $clippingAllow,
        'cases' => array_map(function (array $c) use ($run) {
            [$memory, $clipping] = $run($c[0], $c[2]);

            return ['id' => $c[0], 'in' => golden_str($c[2]), 'memory' => $memory, 'clipping' => $clipping];
        }, $inputs['hand']),
    ];
    foreach ($inputs['fuzz'] as $name => $list) {
        $data[$name] = array_map(fn (string $in, int $i) => [golden_str($in), ...$run("{$name}-{$i}", $in)], $list, array_keys($list));
    }
    $data['not_idempotent'] = $notIdempotent;

    return $data;
});
