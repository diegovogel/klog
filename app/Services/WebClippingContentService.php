<?php

namespace App\Services;

use Closure;

class WebClippingContentService
{
    /** @var array<int, string> Elements to strip along with their contents */
    private const STRIP_ELEMENTS = [
        'script', 'style', 'nav', 'header', 'footer',
        'aside', 'noscript', 'iframe', 'svg', 'form',
        'button', 'menu',
    ];

    /** @var array<int, string> Allowed structural tags for strip_tags(), and for HtmlSanitizer's stored-content check */
    public const ALLOWED_TAGS = ['h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'p', 'ul', 'ol', 'li', 'br', 'blockquote'];

    /**
     * PCRE's default of 1,000,000 is too low for a large page: preg_replace()
     * then returns null and the clipping keeps no text.
     */
    private const BACKTRACK_LIMIT = '1000000000';

    public function __construct(private PublicHttpClient $client) {}

    /**
     * Fetch a URL and extract its readable text content as minimal HTML.
     *
     * @return array{title: ?string, content: ?string}
     */
    public function extractText(string $url): array
    {
        // A page over the client's size limit is refused, not cut: a cut page
        // loses its closing tags, and the text of a script or of the head
        // would be kept as content.
        try {
            $response = $this->client->request()
                ->timeout(15)
                ->connectTimeout(10)
                ->withUserAgent('Klog/1.0 (personal archiver)')
                ->get($url);
        } catch (NonPublicUrlException|ResponseTooLargeException) {
            return ['title' => null, 'content' => null];
        }

        if (! $response->successful()) {
            return ['title' => null, 'content' => null];
        }

        $html = $response->body();

        return $this->withRaisedBacktrackLimit(fn (): array => [
            'title' => $this->extractTitle($html),
            'content' => $this->extractContent($html),
        ]);
    }

    /**
     * Run $extract with PCRE's backtrack limit raised, and put it back.
     */
    private function withRaisedBacktrackLimit(Closure $extract): mixed
    {
        $previous = ini_set('pcre.backtrack_limit', self::BACKTRACK_LIMIT);

        try {
            return $extract();
        } finally {
            if ($previous !== false) {
                ini_set('pcre.backtrack_limit', $previous);
            }
        }
    }

    /**
     * A pattern for an element with its contents. An opening tag with no end
     * tag after it means no later one has an end tag either, so (*COMMIT)
     * stops there: trying each in turn takes quadratic time.
     */
    private static function elementPattern(string $open, string $contents, ?string $close = null): string
    {
        return '/<'.$open.'(?:[^>]*+>'.$contents.'<\/'.($close ?? $open).'>|(*COMMIT)(*FAIL))/si';
    }

    /**
     * Extract the <title> tag content.
     */
    private function extractTitle(string $html): ?string
    {
        if (preg_match(self::elementPattern('title', '(.*?)'), $html, $matches)) {
            $title = trim(html_entity_decode($matches[1], ENT_QUOTES | ENT_HTML5, 'UTF-8'));

            return $title !== '' ? $title : null;
        }

        return null;
    }

    /**
     * Extract readable content as minimal structural HTML.
     */
    private function extractContent(string $html): ?string
    {
        // Isolate <body> content if present
        if (preg_match(self::elementPattern('body', '(.*)'), $html, $matches)) {
            $html = $matches[1];
        }

        // Remove elements that should be stripped entirely (tag + contents)
        foreach (self::STRIP_ELEMENTS as $tag) {
            $html = preg_replace(self::elementPattern($tag.'\b', '.*?', $tag), '', $html);
            // Handle self-closing variants. Nothing may follow [^>]* but ">":
            // a second pattern over the same characters backtracks
            // quadratically on a long run of whitespace.
            $html = preg_replace(
                '/<'.$tag.'\b[^>]*>/si',
                '',
                $html
            );
        }

        // Strip all tags except structural ones (also removes all attributes)
        $html = strip_tags($html, self::ALLOWED_TAGS);

        // Remove attributes from remaining tags (strip_tags keeps them)
        $html = $this->stripAttributes($html);

        // Decode HTML entities
        $html = html_entity_decode($html, ENT_QUOTES | ENT_HTML5, 'UTF-8');

        // Re-apply strip_tags after entity decoding to catch any encoded tags
        // that were decoded into real tags (e.g., &lt;script&gt; → <script>).
        // An encoded allowed tag survives this with its attributes, event
        // handlers included, and the result is rendered unescaped.
        $html = strip_tags($html, self::ALLOWED_TAGS);
        $html = $this->stripAttributes($html);

        // Collapse runs of whitespace (spaces/tabs) within text to single spaces
        $html = preg_replace('/[^\S\n]+/', ' ', $html);

        // Remove blank lines and excessive newlines
        $html = preg_replace('/\n\s*\n/', "\n", $html);

        // Trim whitespace around tags and the whole string
        $html = preg_replace('/>\s+</', '><', $html);
        $html = trim($html);

        // Remove empty tags (e.g., <p></p>, <li></li>)
        $html = preg_replace('/<(\w+)><\/\1>/', '', $html);
        $html = trim($html);

        return $html !== '' ? $html : null;
    }

    /**
     * Reduce every tag to its bare name, dropping all content if a pattern
     * fails rather than letting unfiltered markup through. End tags lose
     * what strip_tags copied after the name, where a browser could read a
     * quote as an attribute value that runs past the content (D26).
     */
    private function stripAttributes(string $html): string
    {
        return preg_replace(['/<(\w+)\s[^>]*>/', '/<\/(\w+)[^>]*>/'], ['<$1>', '</$1>'], $html) ?? '';
    }
}
