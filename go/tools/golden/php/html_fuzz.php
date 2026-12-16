<?php

declare(strict_types=1);

/**
 * The html-parity spike's seeded generator: short strings built from tokens
 * that exercise strip_tags' state machine, the attribute and URL regexes and
 * the entity decoder. "wide" mixes markup, entities and Unicode; "narrow" is
 * dense on the state machine. The spike's 2.3 million generated cases are
 * what found the php_tag_find() slash rule; the goldens keep a seeded sample.
 *
 * @return list<string> distinct inputs
 */
function html_fuzz_inputs(int $count, int $seed, string $alphabet): array
{
    $wide = [
        '<', '<', '<', '>', '>', '>', '/', '/', '"', '"', "'", "'", '=', '=', ' ', ' ', ' ', "\n", "\t", "\r", "\x0b", "\x0c", "\x00",
        '!', '--', '-', '?', '(', ')', '\\', '&', ';', '#', 'x', '[', ']', '%', '`', ':',
        'a', 'a', 'A', 'b', 'br', 'BR', 'em', 'strong', 'STRONG', 'p', 'P', 'li', 'ul', 'ol', 'h1', 'h6', 'h7', 'blockquote', 'div', 'span',
        'script', 'SCRIPT', 'style', 'nav', 'header', 'head', 'footer', 'aside', 'noscript', 'iframe', 'svg', 'form', 'button', 'menu', 'body', 'title', 'TITLE',
        '<a', '<a ', '</a>', '<p>', '</p>', '<p ', '<br>', '<br/>', '<strong>', '</strong>', '<em>', '</em>', '<script>', '</script>', '<style>', '</style>',
        '<body>', '</body>', '<title>', '</title>', '<nav>', '</nav>', '<svg>', '</svg>', '<li>', '</li>', '<ul>', '</ul>', '<h1>', '</h1>',
        '<!--', '-->', '<!', '<?', '?>', '<?xml', '<?php', '<!DOCTYPE', '<!doctype', '<![CDATA[', ']]>',
        'href', 'HREF', 'target', 'rel', 'onclick', 'style', 'class', 'title',
        'href="https://example.com/"', "href='http://x'", 'href="javascript:alert(1)"', 'href=https://x', 'target="_blank"', 'rel="noopener noreferrer"',
        'onclick="alert(1)"', "onclick='alert(1)'", 'onclick=alert(1)', 'https://', 'http://', 'HTTPS://', 'javascript:', 'data:',
        '&lt;', '&gt;', '&amp;', '&quot;', '&apos;', '&#39;', '&#60;', '&#62;', '&#x3c;', '&#x3E;', '&nbsp;', '&mdash;', '&lt', '&amp', '&LT;', '&GT;', '&Tab;', '&NewLine;', '&#32;', '&#0;', '&#x0;',
        '&#', '&#x', '&x', '&notit;', '&bogus;',
        'text', 'Hello world', '1', '0', '_', '-x', '.', ',', "\u{00A0}", "\u{017F}", "\u{212A}", "\u{1F600}", "\u{200F}", "\xff", "\xc3",
    ];
    $narrow = ['<', '<', '<', '>', '>', '>', '/', '"', "'", ' ', "\n", '!', '-', '-', '?', 'p', 'P', 'a', 'x', 'l', 'm', 'e', 'E', '(', ')', '\\', "\x00", '=',
        'DOCTYP', 'doctyp', 'xm', 'XM', '&lt;', '&gt;', '&', '#', ';', 'x3c', '60', 'lt', 'gt', 'amp', 'br', 'h1'];
    $tok = $alphabet === 'narrow' ? $narrow : $wide;
    $maxLen = $alphabet === 'narrow' ? 18 : 24;

    mt_srand($seed);
    $n = count($tok);
    $seen = [];
    $out = [];
    while (count($out) < $count) {
        $len = mt_rand(1, $maxLen);
        $s = '';
        for ($j = 0; $j < $len; $j++) {
            $s .= $tok[mt_rand(0, $n - 1)];
        }
        if (! isset($seen[$s])) {
            $seen[$s] = true;
            $out[] = $s;
        }
    }

    return $out;
}

/**
 * The corpus and the generated sets every HTML golden runs.
 *
 * @return array{hand: list<array{string, string, string}>, fuzz: array<string, list<string>>}
 */
function html_inputs(): array
{
    $cases = require __DIR__.'/html_corpus.php';
    $hand = [];
    $counters = [];
    foreach ($cases as [$group, $input]) {
        $counters[$group] = ($counters[$group] ?? 0) + 1;
        $hand[] = [sprintf('%s-%03d', $group, $counters[$group]), $group, $input];
    }

    return [
        'hand' => $hand,
        'fuzz' => [
            'fuzz_wide' => html_fuzz_inputs(HTML_FUZZ_WIDE, 20261214, 'wide'),
            'fuzz_narrow' => html_fuzz_inputs(HTML_FUZZ_NARROW, 20261215, 'narrow'),
        ],
    ];
}

const HTML_FUZZ_WIDE = 5000;

const HTML_FUZZ_NARROW = 10000;
