<?php

// strwidth.json: the code points mb_strwidth() counts as two columns, which
// Str::limit cuts an error mail's subject by (go/tools/widthtable makes
// go/internal/mail/width_table.go from it). Every other code point is one column.
// Surrogates are not characters and are skipped.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

return golden_script(function (): array {
    $wide = (function (): Generator {
        for ($cp = 0; $cp <= 0x10FFFF; $cp++) {
            if ($cp >= 0xD800 && $cp <= 0xDFFF) {
                continue;
            }
            $width = mb_strwidth(mb_chr($cp, 'UTF-8'), 'UTF-8');
            if ($width === 2) {
                yield $cp;
            } elseif ($width !== 1) {
                throw new RuntimeException("code point {$cp} is {$width} columns wide");
            }
        }
    })();

    return ['wide' => golden_ranges($wide)];
});
