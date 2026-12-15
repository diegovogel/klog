<?php

// index_text.json: SearchIndexer::extractText() over the HTML corpus, over
// HtmlSanitizer's output for it (what memories.content really holds), and
// over the seeded sets. The Go port sanitize.IndexText must give the same
// bytes for every case.

declare(strict_types=1);

require_once __DIR__.'/lib.php';
require_once __DIR__.'/html_fuzz.php';


return golden_script(function (): array {
    $sanitizer = new App\Services\HtmlSanitizer;
    $extract = fn (string $html): string => App\Services\SearchIndexer::extractText($html);

    $inputs = html_inputs();
    $cases = [];
    foreach ($inputs['hand'] as [$id, , $in]) {
        $cases[] = ['id' => $id, 'in' => golden_str($in), 'out' => golden_str($extract($in))];
        $stored = $sanitizer->sanitize($in);
        if ($stored !== null && $stored !== $in) {
            $cases[] = ['id' => "sanitized-{$id}", 'in' => golden_str($stored), 'out' => golden_str($extract($stored))];
        }
    }
    $data = ['cases' => $cases];
    foreach ($inputs['fuzz'] as $name => $list) {
        $data[$name] = array_map(fn (string $in) => [golden_str($in), golden_str($extract($in))], $list);
    }

    return $data;
});
