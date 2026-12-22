<?php

// str_limit.json: Str::limit($value, 80), as ErrorOccurred cuts an error
// mail's subject, for go/internal/mail.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use Illuminate\Support\Str;

return golden_script(function (): array {
    $inputs = [
        'empty' => '',
        'short' => 'short',
        'two hundred' => str_repeat('x', 200),
        'eighty' => str_repeat('a', 80),
        'eighty one' => str_repeat('a', 81),
        'fifty wide' => str_repeat("\u{6F22}", 50),
        'forty one wide' => str_repeat("\u{6F22}", 41),
        'forty wide' => str_repeat("\u{6F22}", 40),
        'two wide past the end' => str_repeat('a', 78)."\u{6F22}\u{5B57}",
        'one wide past the end' => str_repeat('a', 79)."\u{6F22}",
        'space at the cut' => str_repeat('a', 79).' bc',
        'spaces before the cut' => str_repeat('a', 77)."  \t  tail",
        'no-break space at the cut' => str_repeat('a', 79)."\u{00A0}bc",
        'ideographic space at the cut' => str_repeat('a', 78)."\u{3000}bc",
        'form feed at the cut' => str_repeat('a', 79)."\fbc",
        'vertical tab at the cut' => str_repeat('a', 79)."\vbc",
        'nulls' => 'a'.str_repeat("\0", 90),
        'zero width spaces' => str_repeat("\u{200B}", 90),
        'emoji' => str_repeat("\u{1F600}", 50),
        'combining marks' => str_repeat("e\u{0301}", 50),
    ];

    $cases = [];
    foreach ($inputs as $name => $input) {
        $cases[] = ['case' => $name, 'in' => golden_str($input), 'out' => golden_str(Str::limit($input, 80))];
    }

    return ['cases' => $cases];
});
