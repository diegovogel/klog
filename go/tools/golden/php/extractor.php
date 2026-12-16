<?php

// extractor.json: WebClippingContentService's extractTitle() and
// extractContent() (after PR 49) over the HTML corpus and the seeded sets.
// The two private methods are called through reflection on an instance built
// without its constructor, so no HTTP client exists and nothing is fetched.
// The Go port sanitize.Extract must give the same bytes for every case.

declare(strict_types=1);

require_once __DIR__.'/lib.php';
require_once __DIR__.'/html_fuzz.php';

return golden_script(function (): array {
    $class = new ReflectionClass(App\Services\WebClippingContentService::class);
    $service = $class->newInstanceWithoutConstructor();
    $titleOf = $class->getMethod('extractTitle');
    $contentOf = $class->getMethod('extractContent');
    $title = fn (string $html): ?string => $titleOf->invoke($service, $html);
    $content = fn (string $html): ?string => $contentOf->invoke($service, $html);

    $inputs = html_inputs();
    $data = [
        'cases' => array_map(fn (array $c) => [
            'id' => $c[0],
            'in' => golden_str($c[2]),
            'title' => golden_str($title($c[2])),
            'content' => golden_str($content($c[2])),
        ], $inputs['hand']),
    ];
    foreach ($inputs['fuzz'] as $name => $list) {
        $data[$name] = array_map(fn (string $in) => [golden_str($in), golden_str($title($in)), golden_str($content($in))], $list);
    }

    return $data;
});
