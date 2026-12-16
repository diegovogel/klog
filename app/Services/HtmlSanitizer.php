<?php

namespace App\Services;

use App\Models\Memory;
use App\Models\WebClipping;
use Closure;
use Illuminate\Support\Facades\Log;
use Illuminate\Support\HtmlString;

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
 * - end tags of the allowed names. The writers keep only the name; rows
 *   written before that may hold junk after it, which browsers drop with the
 *   tag. The token ends where a browser's tokenizer ends it, so a quote that
 *   opens an attribute value in the junk carries the tag past any '>' up to
 *   its closing quote, and junk whose quote is still open at the end of the
 *   content fails.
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

    /** The href values sanitizeTag() keeps, and the stored-content check accepts */
    private const SAFE_HREF = '/^\s*https?:\/\//i';

    private const ASCII_SPACE = " \t\n\x0B\f\r";

    /** The whitespace of the HTML tokenizer (a CR reaches it as LF); unlike ASCII_SPACE, no vertical tab */
    private const HTML_SPACE = " \t\n\f\r";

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

        // strip_tags copies an end tag as written; keep its name only (D26)
        $html = preg_replace('/<\/(\w+)[^>]*>/', '</$1>', $html);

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
            if ($name === 'href' && ! preg_match(self::SAFE_HREF, $value)) {
                continue;
            }

            $kept[] = $name.'="'.htmlspecialchars($value, ENT_QUOTES, 'UTF-8').'"';
        }

        $attrHtml = empty($kept) ? '' : ' '.implode(' ', $kept);

        return "<{$tag}{$attrHtml}>";
    }

    /**
     * A memory's content as the card prints it: raw when it passes the
     * stored-content check, else escaped, and the memory id (never the
     * content) logged at warning.
     */
    public function storedMemoryHtml(Memory $memory): HtmlString
    {
        return $this->storedHtml((string) $memory->content, $this->passesStoredMemoryCheck((string) $memory->content), ['memory_id' => $memory->id]);
    }

    /**
     * A web clipping's content as the card prints it, as storedMemoryHtml().
     */
    public function storedClippingHtml(WebClipping $webClipping): HtmlString
    {
        return $this->storedHtml((string) $webClipping->content, $this->passesStoredClippingCheck((string) $webClipping->content), ['web_clipping_id' => $webClipping->id]);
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
    private function storedHtml(string $content, bool $passes, array $row): HtmlString
    {
        if (! $passes) {
            Log::warning('Stored content failed the stored-content check and was printed escaped', $row);
        }

        return new HtmlString($passes ? $content : e($content));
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
        foreach ([...array_keys(self::ALLOWED), 'p'] as $name) {
            if ($this->startsAt($s, $i, "<{$name}>")) {
                return strlen($name) + 2;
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

        if ($this->nameIn($name, WebClippingContentService::ALLOWED_TAGS) && $this->startsAt($s, $j, '>')) {
            return $j + 1 - $i;
        }

        return $this->selfClosedTag($s, $i, WebClippingContentService::ALLOWED_TAGS);
    }

    private function clippingEndTag(string $s, int $i): int
    {
        return $this->endTag($s, $i, WebClippingContentService::ALLOWED_TAGS);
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
     * whitespace and junk up to the '>' where a browser ends the tag (see
     * endTagState()). The junk holds no NUL, and a '<' in it is followed by
     * whitespace, as in strip_tags' tag buffer.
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

        for ($k = $j, $state = 'tag name'; $k < $length; $k++) {
            if ($s[$k] === "\0" || ($s[$k] === '<' && ($k + 1 === $length || ! $this->isAsciiSpace($s[$k + 1])))) {
                return 0;
            }

            $state = $this->endTagState($state, $s[$k]);

            if ($state === 'end') {
                return $k + 1 - $i;
            }
        }

        return 0;
    }

    /**
     * The HTML tokenizer's state after byte $c inside a tag, from tag name
     * state on ("end" once the tag is emitted). A quote opens an attribute
     * value only right after '=', and a '>' inside a quoted value does not
     * end the tag. Reconsumed bytes go straight to the state they land in.
     */
    private function endTagState(string $state, string $c): string
    {
        $space = str_contains(self::HTML_SPACE, $c);

        return match ($state) {
            'tag name' => $space ? 'before name' : ($c === '/' ? 'self-closing' : ($c === '>' ? 'end' : 'tag name')),
            'before name', 'self-closing' => $space ? 'before name' : ($c === '/' ? 'self-closing' : ($c === '>' ? 'end' : 'name')),
            'name' => $space ? 'after name' : ($c === '/' ? 'self-closing' : ($c === '>' ? 'end' : ($c === '=' ? 'before value' : 'name'))),
            'after name' => $space ? 'after name' : ($c === '/' ? 'self-closing' : ($c === '>' ? 'end' : ($c === '=' ? 'before value' : 'name'))),
            'before value' => $space ? 'before value' : ($c === '"' ? 'double' : ($c === "'" ? 'single' : ($c === '>' ? 'end' : 'unquoted'))),
            'double' => $c === '"' ? 'after value' : 'double',
            'single' => $c === "'" ? 'after value' : 'single',
            'unquoted' => $space ? 'before name' : ($c === '>' ? 'end' : 'unquoted'),
            'after value' => $space ? 'before name' : ($c === '/' ? 'self-closing' : ($c === '>' ? 'end' : 'name')),
        };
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
                || ($name === 'href' && $value !== '' && preg_match(self::SAFE_HREF, $value) !== 1)) {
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
     * Whether $value could be htmlspecialchars output, as sanitizeTag()
     * writes it: valid UTF-8, no NUL, quote, '<' or '>', and every '&'
     * starting a reference it writes.
     */
    private function isEscapedValue(string $value): bool
    {
        return ! str_contains($value, "\0")
            && htmlspecialchars(htmlspecialchars_decode($value, ENT_QUOTES), ENT_QUOTES, 'UTF-8') === $value;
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
