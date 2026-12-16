<?php

// stored_check.json: the stored-content check (HtmlSanitizer's
// passesStoredMemoryCheck and passesStoredClippingCheck, D26) over every
// input of tests/Feature/StoredContentCheckTest.php that is about the check
// itself, for go/internal/sanitize (StoredMemory, StoredClipping) and
// tools/htmloracle (x/net/html against PHP's lexbor parser).
//
// The inputs are read from the test file, so they cannot drift from it: its
// seeded generator storedContentFuzzInputs() and its storedContentKeeps
// FollowingMarkup() are taken from the file by PHP's tokenizer and
// evaluated, and so is the list each `it` block assigns ($inputs or $pages,
// seeds included). The two inputs of "has the writers keep only the name of
// an end tag" are written here, and checked to appear in the file.
//
// Groups (each row a compact array; strings are golden strings, lib.php):
//   "sanitizer": the inputs of "accepts everything the sanitizer writes"
//     (17 hand inputs, then seed 26): [in, sanitize(in), memory check of the
//     output, clipping check of the output, keeps_following of the output];
//     the last three are null when sanitize() returns null.
//   "extractor": the pages of "accepts everything the extractor writes" (7
//     hand pages, then seed 2626 wrapped in <body>): [page, extracted content,
//     memory check, clipping check, keeps_following], null likewise. The
//     content is extractContent() of the page, which is what extractText()
//     returns for a fetched body (the test fakes the fetch).
//   "browser": the inputs of "never accepts content that swallows the markup
//     after it" (5 hand inputs, then seed 2026): [in, memory check, clipping
//     check, keeps_following].
//   "end_tag_names": the two writer outputs that test asserts.
// In each group, "hand" holds the rows of the hand inputs, and "seeded" the
// rows of the seeded ones as one golden string: their JSON array, which
// lib.php stores deflated (the file would otherwise be 3.7 MB). "seed" and
// "count" say which call of storedContentFuzzInputs() made them.

declare(strict_types=1);

require_once __DIR__.'/lib.php';

use App\Services\HtmlSanitizer;
use App\Services\WebClippingContentService;

return golden_script(function (): array {
    $file = base_path('tests/Feature/StoredContentCheckTest.php');
    $source = file_get_contents($file);
    $tokens = PhpToken::tokenize($source);

    // The file's top-level use statements, so evaluated code resolves names
    // as the file does.
    $uses = '';
    foreach ($tokens as $i => $t) {
        if ($t->is(T_FUNCTION)) {
            break;
        }
        if ($t->is(T_USE)) {
            $j = $i;
            while ($tokens[$j]->text !== ';') {
                $uses .= $tokens[$j++]->text;
            }
            $uses .= ";\n";
        }
    }

    // The code from token $from through the token that closes the bracket
    // opened at or after $from (or the ; at depth 0 when $untilSemicolon).
    $span = function (int $from, bool $untilSemicolon) use ($tokens): array {
        $depth = 0;
        $code = '';
        $opened = false;
        for ($j = $from; $j < count($tokens); $j++) {
            $text = $tokens[$j]->text;
            if ($untilSemicolon && $depth === 0 && $text === ';') {
                return [$code, $j];
            }
            $code .= $text;
            if (in_array($text, ['(', '[', '{'], true) || $tokens[$j]->is([T_CURLY_OPEN, T_DOLLAR_OPEN_CURLY_BRACES])) {
                $depth++;
                $opened = true;
            } elseif (in_array($text, [')', ']', '}'], true)) {
                $depth--;
                if (! $untilSemicolon && $opened && $depth === 0) {
                    return [$code, $j];
                }
            }
        }
        throw new RuntimeException('unbalanced code in the test file');
    };

    $function = function (string $name) use ($tokens, $span): string {
        foreach ($tokens as $i => $t) {
            if ($t->is(T_FUNCTION) && $tokens[$i + 2]->text === $name) {
                $j = $i;
                while ($tokens[$j]->text !== '{') {
                    $j++;
                }
                [$body] = $span($j, false);
                $head = '';
                for ($k = $i; $k < $j; $k++) {
                    $head .= $tokens[$k]->text;
                }

                return $head.$body;
            }
        }
        throw new RuntimeException("no function {$name} in the test file");
    };

    // The value an `it` block titled $title assigns to $variable first.
    $assigned = function (string $title, string $variable) use ($tokens, $span): string {
        foreach ($tokens as $i => $t) {
            if (! ($t->is(T_STRING) && $t->text === 'it')) {
                continue;
            }
            $j = $i + 1;
            while ($tokens[$j]->is(T_WHITESPACE) || $tokens[$j]->text === '(') {
                $j++;
            }
            if (! $tokens[$j]->is(T_CONSTANT_ENCAPSED_STRING) || eval('return '.$tokens[$j]->text.';') !== $title) {
                continue;
            }
            for (; $j < count($tokens); $j++) {
                if ($tokens[$j]->is(T_VARIABLE) && $tokens[$j]->text === $variable) {
                    $k = $j + 1;
                    while ($tokens[$k]->is(T_WHITESPACE)) {
                        $k++;
                    }
                    if ($tokens[$k]->text === '=') {
                        [$code] = $span($k + 1, true);

                        return trim($code);
                    }
                }
            }
        }
        throw new RuntimeException("no {$variable} assigned in it('{$title}')");
    };

    eval($uses.$function('storedContentFuzzInputs').$function('storedContentKeepsFollowingMarkup'));
    $list = function (string $title, string $variable, int $hand) use ($uses, $assigned): array {
        $value = eval($uses.'return '.$assigned($title, $variable).';');
        if (! is_array($value) || ! array_is_list($value) || count($value) <= $hand) {
            throw new RuntimeException("it('{$title}') {$variable} is not the list expected");
        }

        return $value;
    };
    $sanitizerInputs = $list('accepts everything the sanitizer writes', '$inputs', 17);
    $extractorPages = $list('accepts everything the extractor writes', '$pages', 7);
    $browserInputs = $list('never accepts content that swallows the markup after it', '$inputs', 5);
    foreach ([[$sanitizerInputs, 17, 26, 3000], [$extractorPages, 7, 2626, 600], [$browserInputs, 5, 2026, 30000]] as [$inputs, $hand, $seed, $count]) {
        if (count($inputs) !== $hand + $count) {
            throw new RuntimeException("expected {$hand} hand inputs and {$count} from seed {$seed}, got ".count($inputs));
        }
    }

    $sanitizer = new HtmlSanitizer;
    $class = new ReflectionClass(WebClippingContentService::class);
    $extractor = $class->newInstanceWithoutConstructor();
    $extractContent = $class->getMethod('extractContent');
    $memoryCheck = fn (string $s): bool => $sanitizer->passesStoredMemoryCheck($s);
    $clippingCheck = fn (string $s): bool => $sanitizer->passesStoredClippingCheck($s);
    $keeps = fn (string $s): bool => storedContentKeepsFollowingMarkup($s);

    $written = function (array $inputs, Closure $write) use ($memoryCheck, $clippingCheck, $keeps): array {
        return array_map(function (string $in) use ($write, $memoryCheck, $clippingCheck, $keeps): array {
            $out = $write($in);

            return $out === null
                ? [golden_str($in), null, null, null, null]
                : [golden_str($in), golden_str($out), $memoryCheck($out), $clippingCheck($out), $keeps($out)];
        }, $inputs);
    };

    $sanitized = $written($sanitizerInputs, fn (string $in): ?string => $sanitizer->sanitize($in));
    $extracted = $written($extractorPages, fn (string $page): ?string => $extractContent->invoke($extractor, $page));
    $browser = array_map(fn (string $in): array => [golden_str($in), $memoryCheck($in), $clippingCheck($in), $keeps($in)], $browserInputs);

    // What the test itself asserts: every writer output passes and keeps
    // the following markup, and each check accepts a browser input only when
    // it keeps it.
    foreach ($sanitized as $row) {
        if ($row[1] !== null && ! ($row[2] && $row[4])) {
            throw new RuntimeException('a sanitizer output fails the check: '.json_encode($row[0]));
        }
    }
    foreach ($extracted as $row) {
        if ($row[1] !== null && ! ($row[3] && $row[4])) {
            throw new RuntimeException('an extractor output fails the check: '.json_encode($row[0]));
        }
    }
    foreach ($browser as $row) {
        if (($row[1] || $row[2]) && ! $row[3]) {
            throw new RuntimeException('a check accepts content that swallows the markup after it: '.json_encode($row[0]));
        }
    }

    $endTagInput = '</em a"=">x</strong junk>';
    $endTagPage = '<body><p>Intro</p></p a"=">more</body>';
    foreach ([$endTagInput, $endTagPage] as $literal) {
        if (! str_contains($source, var_export($literal, true))) {
            throw new RuntimeException('the test file no longer holds '.var_export($literal, true));
        }
    }

    $group = fn (array $rows, int $hand, int $seed): array => [
        'seed' => $seed,
        'count' => count($rows) - $hand,
        'hand' => array_slice($rows, 0, $hand),
        'seeded' => golden_str(json_encode(array_slice($rows, $hand), JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE | JSON_THROW_ON_ERROR)),
    ];

    return [
        'sanitizer' => $group($sanitized, 17, 26),
        'extractor' => $group($extracted, 7, 2626),
        'browser' => $group($browser, 5, 2026),
        'end_tag_names' => [
            'sanitizer' => [golden_str($endTagInput), golden_str($sanitizer->sanitize($endTagInput))],
            'extractor' => [golden_str($endTagPage), golden_str($extractContent->invoke($extractor, $endTagPage))],
        ],
    ];
});
