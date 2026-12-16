<?php

// sanitizer.json: HtmlSanitizer::sanitize() over the HTML corpus
// (html_corpus.php) and the seeded sets (html_fuzz.php). The Go port
// sanitize.Memory must give the same bytes for every case.

declare(strict_types=1);

require_once __DIR__.'/lib.php';
require_once __DIR__.'/html_fuzz.php';

return golden_script(function (): array {
    $sanitizer = new App\Services\HtmlSanitizer;
    $inputs = html_inputs();

    $data = [
        // sanitize(null), from HtmlSanitizerTest; the Go port takes a string.
        'null_input' => golden_str($sanitizer->sanitize(null)),
        'cases' => array_map(fn (array $c) => [
            'id' => $c[0],
            'in' => golden_str($c[2]),
            'out' => golden_str($sanitizer->sanitize($c[2])),
        ], $inputs['hand']),
    ];
    foreach ($inputs['fuzz'] as $name => $list) {
        $data[$name] = array_map(fn (string $in) => [golden_str($in), golden_str($sanitizer->sanitize($in))], $list);
    }

    return $data;
});
