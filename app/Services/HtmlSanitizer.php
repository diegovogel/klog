<?php

namespace App\Services;

use Closure;
use Illuminate\Support\Facades\Log;

/**
 * The write path for memory content (sanitize) and the read path for stored
 * memory and clipping content (the stored-content check of go-port-architecture
 * 3.3, register row D26).
 *
 * The check accepts exactly the token shapes the writers produce, so a row the
 * app wrote is printed raw and a hand-edited or legacy row that holds anything
 * else is printed escaped. Every shape it accepts is inert when a browser parses
 * it inside a div:
 *
 * - text, where a '<' is followed by ASCII whitespace or ends the string (HTML
 *   reads both as a literal '<'), and no NUL byte appears;
 * - start tags in the form the writer emits;
 * - end tags of the allowed names, which strip_tags copies as written, junk
 *   after the name included. Browsers drop an end tag's attributes, and no '>'
 *   can appear inside the junk or inside an accepted attribute value.
 *
 * Memory start tags: <strong>, <em>, <br>, <a>, and <a> with href, target and
 * rel written as ` name="value"` by sanitizeTag() (href empty or http(s), the
 * value as htmlspecialchars writes it); <strong/>, <em/>, <a/> and <br/> in any
 * case, which strip_tags keeps and the sanitizer's regex does not rewrite. Plus
 * the bare <p> and </p> of DemoSeeder::paragraphs(), which skips the sanitizer.
 *
 * Clipping start tags (WebClippingContentService): an allowed name in any case,
 * as <name> or <name/>, never with attributes.
 *
 * go/internal/sanitize/stored.go is the Go port: both must accept and reject the
 * same strings.
 */
class HtmlSanitizer
{
    /** @var array<string, array<string>> Allowed tags and their permitted attributes */
    private const ALLOWED = [
        'strong' => [],
        'em' => [],
        'a' => ['href', 'target', 'rel'],
        'br' => [],
    ];

    /**
     * WebClippingContentService::ALLOWED_TAGS as names, in its order.
     *
     * @var array<int, string>
     */
    private const CLIPPING_TAGS = ['h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'p', 'ul', 'ol', 'li', 'br', 'blockquote'];

    /** @var array<int, string> The start tags of a memory accepted byte for byte */
    private const MEMORY_EXACT_START_TAGS = ['<strong>', '<em>', '<br>', '<a>', '<p>'];

    /** @var array<int, string> The references htmlspecialchars writes with ENT_QUOTES */
    private const ESCAPED_REFERENCES = ['&amp;', '&quot;', '&#039;', '&lt;', '&gt;'];

    private const ASCII_SPACE = " \t\n\x0B\f\r";

    private const WORD_BYTES = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_';

    /**
     * Sanitize HTML to only allow a strict whitelist of tags and attributes.
     */
    public function sanitize(?string $html): ?string
    {
        if ($html === null || trim($html) === '') {
            return null;
        }

        $allowedTags = implode('', array_map(
            fn (string $tag) => "<{$tag}>",
            array_keys(self::ALLOWED),
        ));

        $html = strip_tags($html, $allowedTags);

        // Strip disallowed attributes from remaining tags
        return preg_replace_callback(
            '/<(\w+)(\s[^>]*)?>/',
            fn (array $matches) => $this->sanitizeTag($matches),
            $html,
        );
    }

    /**
     * @param  array<int, string>  $matches
     */
    private function sanitizeTag(array $matches): string
    {
        $tag = strtolower($matches[1]);
        $attrString = $matches[2] ?? '';

        $allowedAttrs = self::ALLOWED[$tag] ?? [];

        if (empty($allowedAttrs) || trim($attrString) === '') {
            return "<{$tag}>";
        }

        // Parse and filter attributes
        preg_match_all('/(\w[\w-]*)=["\']([^"\']*)["\']/', $attrString, $attrMatches, PREG_SET_ORDER);

        $kept = [];
        foreach ($attrMatches as $attr) {
            $name = strtolower($attr[1]);
            $value = $attr[2];

            if (! in_array($name, $allowedAttrs, true)) {
                continue;
            }

            // Only allow http/https URLs in href (blocks javascript:, data:, etc.)
            if ($name === 'href' && ! preg_match('/^\s*https?:\/\//i', $value)) {
                continue;
            }

            $kept[] = $name.'="'.htmlspecialchars($value, ENT_QUOTES, 'UTF-8').'"';
        }

        $attrHtml = empty($kept) ? '' : ' '.implode(' ', $kept);

        return "<{$tag}{$attrHtml}>";
    }

    /**
     * Whether stored memory content may be printed raw. Content that fails is
     * logged at warning with the memory id, never with the content.
     */
    public function trustStoredMemoryContent(int $memoryId, string $content): bool
    {
        return $this->trustStored($this->passesStoredMemoryCheck($content), ['memory_id' => $memoryId]);
    }

    /**
     * Whether stored clipping content may be printed raw. Content that fails is
     * logged at warning with the web clipping id, never with the content.
     */
    public function trustStoredClippingContent(int $webClippingId, string $content): bool
    {
        return $this->trustStored($this->passesStoredClippingCheck($content), ['web_clipping_id' => $webClippingId]);
    }

    /**
     * The stored-content check for memories.content.
     */
    public function passesStoredMemoryCheck(string $content): bool
    {
        return $this->passesStoredCheck($content, $this->memoryStartTag(...), $this->memoryEndTag(...));
    }

    /**
     * The stored-content check for web_clippings.content.
     */
    public function passesStoredClippingCheck(string $content): bool
    {
        return $this->passesStoredCheck($content, $this->clippingStartTag(...), $this->clippingEndTag(...));
    }

    /**
     * @param  array<string, int>  $row
     */
    private function trustStored(bool $passes, array $row): bool
    {
        if (! $passes) {
            Log::warning('Stored content failed the stored-content check and was printed escaped', $row);
        }

        return $passes;
    }

    /**
     * Walk the content token by token. $start and $end return the length of
     * the tag token at an offset, or 0 when the policy accepts none there.
     *
     * @param  Closure(string, int): int  $start
     * @param  Closure(string, int): int  $end
     */
    private function passesStoredCheck(string $s, Closure $start, Closure $end): bool
    {
        $length = strlen($s);

        for ($i = 0; $i < $length;) {
            $i += strcspn($s, "<\0", $i);

            if ($i >= $length) {
                break;
            }

            if ($s[$i] === "\0") {
                return false;
            }

            if ($i + 1 === $length || $this->isAsciiSpace($s[$i + 1])) {
                $i++;

                continue;
            }

            $token = $s[$i + 1] === '/' ? $end($s, $i) : $start($s, $i);

            if ($token === 0) {
                return false;
            }

            $i += $token;
        }

        return true;
    }

    private function memoryStartTag(string $s, int $i): int
    {
        foreach (self::MEMORY_EXACT_START_TAGS as $exact) {
            if ($this->startsAt($s, $i, $exact)) {
                return strlen($exact);
            }
        }

        $selfClosed = $this->selfClosedTag($s, $i, array_keys(self::ALLOWED));

        return $selfClosed > 0 ? $selfClosed : $this->linkTag($s, $i);
    }

    private function memoryEndTag(string $s, int $i): int
    {
        if ($this->startsAt($s, $i, '</p>')) {
            return strlen('</p>');
        }

        return $this->endTag($s, $i, array_keys(self::ALLOWED));
    }

    private function clippingStartTag(string $s, int $i): int
    {
        $name = $this->wordAt($s, $i + 1);
        $j = $i + 1 + strlen($name);

        if (! $this->nameIn($name, self::CLIPPING_TAGS)) {
            return 0;
        }

        if ($this->startsAt($s, $j, '>')) {
            return $j + 1 - $i;
        }

        if ($this->startsAt($s, $j, '/>')) {
            return $j + 2 - $i;
        }

        return 0;
    }

    private function clippingEndTag(string $s, int $i): int
    {
        return $this->endTag($s, $i, self::CLIPPING_TAGS);
    }

    /**
     * "<name/>" for a name in $names, any case.
     *
     * @param  array<int, string>  $names
     */
    private function selfClosedTag(string $s, int $i, array $names): int
    {
        $name = $this->wordAt($s, $i + 1);
        $j = $i + 1 + strlen($name);

        return $this->nameIn($name, $names) && $this->startsAt($s, $j, '/>') ? $j + 2 - $i : 0;
    }

    /**
     * "</name" with a name in $names, any case, then ">", "/>", or ASCII
     * whitespace and junk up to the next '>'. The junk holds no NUL, and a '<'
     * in it is followed by whitespace, as in strip_tags' tag buffer.
     *
     * @param  array<int, string>  $names
     */
    private function endTag(string $s, int $i, array $names): int
    {
        $length = strlen($s);
        $name = $this->wordAt($s, $i + 2);
        $j = $i + 2 + strlen($name);

        if (! $this->nameIn($name, $names) || $j >= $length) {
            return 0;
        }

        if ($s[$j] === '>') {
            return $j + 1 - $i;
        }

        if ($this->startsAt($s, $j, '/>')) {
            return $j + 2 - $i;
        }

        if (! $this->isAsciiSpace($s[$j])) {
            return 0;
        }

        for ($k = $j; $k < $length; $k++) {
            if ($s[$k] === '>') {
                return $k + 1 - $i;
            }

            if ($s[$k] === "\0" || ($s[$k] === '<' && ($k + 1 === $length || ! $this->isAsciiSpace($s[$k + 1])))) {
                return 0;
            }
        }

        return 0;
    }

    /**
     * "<a" followed by one or more ` name="value"` pairs as sanitizeTag()
     * writes them, then ">". An empty href passes because sanitizeTag()
     * writes one when htmlspecialchars returns '' for an invalid UTF-8 value;
     * it is inert, and Go accepts it too.
     */
    private function linkTag(string $s, int $i): int
    {
        if (! $this->startsAt($s, $i, '<a ')) {
            return 0;
        }

        $j = $i + strlen('<a');

        while ($this->startsAt($s, $j, ' ')) {
            $j++;
            $name = null;

            foreach (self::ALLOWED['a'] as $attribute) {
                if ($this->startsAt($s, $j, $attribute.'="')) {
                    $name = $attribute;
                }
            }

            if ($name === null) {
                return 0;
            }

            $j += strlen($name) + 2;
            $close = strpos($s, '"', $j);

            if ($close === false) {
                return 0;
            }

            $value = substr($s, $j, $close - $j);

            if (! $this->isEscapedValue($value)
                || ($name === 'href' && $value !== '' && preg_match('/^[\t\n\x0B\f\r ]*[Hh][Tt][Tt][Pp][Ss]?:\/\//', $value) !== 1)) {
                return 0;
            }

            $j = $close + 1;
        }

        if ($j === $i + strlen('<a') || ! $this->startsAt($s, $j, '>')) {
            return 0;
        }

        return $j + 1 - $i;
    }

    /**
     * Whether $value could be htmlspecialchars output: valid UTF-8, no NUL,
     * quote, '<' or '>', and every '&' starting a reference it writes.
     */
    private function isEscapedValue(string $value): bool
    {
        if (preg_match('//u', $value) !== 1 || strpbrk($value, "\0\"'<>") !== false) {
            return false;
        }

        for ($k = strpos($value, '&'); $k !== false; $k = strpos($value, '&', $k + 1)) {
            $known = array_filter(self::ESCAPED_REFERENCES, fn (string $reference): bool => $this->startsAt($value, $k, $reference));

            if ($known === []) {
                return false;
            }
        }

        return true;
    }

    /**
     * The run of PCRE \w bytes at $i.
     */
    private function wordAt(string $s, int $i): string
    {
        return $i < strlen($s) ? substr($s, $i, strspn($s, self::WORD_BYTES, $i)) : '';
    }

    /**
     * @param  array<int, string>  $names
     */
    private function nameIn(string $name, array $names): bool
    {
        return in_array(strtolower($name), $names, true);
    }

    private function startsAt(string $s, int $i, string $prefix): bool
    {
        return substr($s, $i, strlen($prefix)) === $prefix;
    }

    private function isAsciiSpace(string $byte): bool
    {
        return $byte !== '' && str_contains(self::ASCII_SPACE, $byte);
    }
}
