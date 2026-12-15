package sanitize

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// The stored-content check (architecture 3.3, defect D26). memory-card.blade.php
// prints stored memory and clipping content raw, so the read path accepts
// exactly the token shapes the writers produce and escapes anything else.
// Every shape accepted here is inert when a browser parses it inside a <div>:
//
//   - text, where '<' is followed by ASCII whitespace or ends the string
//     (HTML reads both as a literal '<'), and no NUL byte appears;
//   - start tags in the form the writer emits (below);
//   - end tags of the allowed names, which strip_tags copies as written,
//     junk after the name included. Browsers drop an end tag's attributes,
//     and since no '>' can appear inside the junk or inside an accepted
//     attribute value, a browser that reads the junk as an unclosed quoted
//     value only discards bytes up to a later '>' that ends a token here.
//
// Memory start tags (HtmlSanitizer): <strong>, <em>, <br>, <a>, and <a> with
// href, target and rel written as ` name="value"` by sanitizeTag (href empty
// or http(s); value escaped by htmlspecialchars, so valid UTF-8 with no quote,
// '<' or '>'); <strong/>, <em/>, <a/> and <br/> in any case, which strip_tags
// keeps and the sanitizer's regex does not rewrite. Plus the bare <p> and </p>
// of DemoSeeder::paragraphs(), which writes content without the sanitizer.
//
// Clipping start tags (the extractor): an allowed name in any case, as
// <name> or <name/>, never with attributes.

// memoryNames and linkAttrs come from the writer's own list, so the check
// and the sanitizer cannot drift apart.
var memoryNames, linkAttrs = func() (names, link []string) {
	for _, t := range memoryTags {
		names = append(names, t.name)
		if t.name == "a" {
			link = t.attrs
		}
	}
	return names, link
}()

// StoredMemory is the read-path check for memories.content. Content that
// passes comes back unchanged with ok true; anything else comes back escaped
// as Blade's {{ }} would print it, with ok false, and the caller logs the row.
func StoredMemory(s string) (HTML, bool) { return stored(s, memoryStartTag, memoryEndTag) }

// StoredClipping is the read-path check for web_clippings.content.
func StoredClipping(s string) (HTML, bool) { return stored(s, clippingStartTag, clippingEndTag) }

func stored(s string, start, end func(string, int) int) (HTML, bool) {
	if checkStored(s, start, end) {
		return HTML{s: s}, true
	}
	return Escape(s), false
}

// checkStored walks s token by token. start and end return the length of
// the tag token at i, or 0 when there is none the policy accepts.
func checkStored(s string, start, end func(string, int) int) bool {
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == 0:
			return false
		case c != '<' || i+1 == len(s) || IsSpace(s[i+1]):
			i++
		default:
			tok := 0
			if s[i+1] == '/' {
				tok = end(s, i)
			} else {
				tok = start(s, i)
			}
			if tok == 0 {
				return false
			}
			i += tok
		}
	}
	return true
}

// wordAt is the run of PCRE \w bytes at i.
func wordAt(s string, i int) string {
	j := i
	for j < len(s) && (isAlnum(s[j]) || s[j] == '_') {
		j++
	}
	return s[i:j]
}

func nameIn(name string, names []string) bool {
	for _, n := range names {
		if equalFoldASCII(name, n) {
			return true
		}
	}
	return false
}

// selfClosedTag is "<name/>" for a name in names, any case.
func selfClosedTag(s string, i int, names []string) int {
	name := wordAt(s, i+1)
	j := i + 1 + len(name)
	if nameIn(name, names) && strings.HasPrefix(s[j:], "/>") {
		return j + 2 - i
	}
	return 0
}

// endTag is "</name" with a name in names, any case, then
// ">", "/>", or ASCII whitespace and junk up to the next '>'. The junk holds
// no NUL, and a '<' in it is followed by whitespace, as in strip_tags' tag
// buffer.
func endTag(s string, i int, names []string) int {
	name := wordAt(s, i+2)
	j := i + 2 + len(name)
	if !nameIn(name, names) || j >= len(s) {
		return 0
	}
	switch {
	case s[j] == '>':
		return j + 1 - i
	case strings.HasPrefix(s[j:], "/>"):
		return j + 2 - i
	case !IsSpace(s[j]):
		return 0
	}
	for k := j; k < len(s); k++ {
		switch {
		case s[k] == '>':
			return k + 1 - i
		case s[k] == 0, s[k] == '<' && (k+1 == len(s) || !IsSpace(s[k+1])):
			return 0
		}
	}
	return 0
}

func memoryEndTag(s string, i int) int {
	if strings.HasPrefix(s[i:], "</p>") {
		return len("</p>")
	}
	return endTag(s, i, memoryNames)
}

func memoryStartTag(s string, i int) int {
	for _, exact := range []string{"<strong>", "<em>", "<br>", "<a>", "<p>"} {
		if strings.HasPrefix(s[i:], exact) {
			return len(exact)
		}
	}
	if n := selfClosedTag(s, i, memoryNames); n > 0 {
		return n
	}
	return linkTag(s, i)
}

// linkTag is "<a" followed by one or more ` name="value"` pairs as
// sanitizeTag writes them, then ">".
func linkTag(s string, i int) int {
	j := i + len("<a")
	if !strings.HasPrefix(s[i:], "<a ") {
		return 0
	}
	for strings.HasPrefix(s[j:], " ") {
		j++
		var name string
		for _, n := range linkAttrs {
			if strings.HasPrefix(s[j:], n+`="`) {
				name = n
			}
		}
		if name == "" {
			return 0
		}
		j += len(name) + 2
		end := strings.IndexByte(s[j:], '"')
		if end < 0 {
			return 0
		}
		value := s[j : j+end]
		if !escapedValue(value) || (name == "href" && value != "" && !reHTTPPrefix.MatchString(value)) {
			return 0
		}
		j += end + 1
	}
	if j == i+len("<a") || !strings.HasPrefix(s[j:], ">") {
		return 0
	}
	return j + 1 - i
}

// escapedValue reports whether v could be htmlspecialchars output: valid
// UTF-8, no NUL, quote, '<' or '>', and every '&' starting one of the five
// references htmlspecialchars writes with ENT_QUOTES.
func escapedValue(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}
	for k := 0; k < len(v); k++ {
		switch v[k] {
		case 0, '"', '\'', '<', '>':
			return false
		case '&':
			refs := []string{"&amp;", "&quot;", "&#039;", "&lt;", "&gt;"}
			if !slices.ContainsFunc(refs, func(r string) bool { return strings.HasPrefix(v[k:], r) }) {
				return false
			}
		}
	}
	return true
}

func clippingStartTag(s string, i int) int {
	name := wordAt(s, i+1)
	j := i + 1 + len(name)
	if !nameIn(name, clippingNames) {
		return 0
	}
	switch {
	case strings.HasPrefix(s[j:], ">"):
		return j + 1 - i
	case strings.HasPrefix(s[j:], "/>"):
		return j + 2 - i
	}
	return 0
}

func clippingEndTag(s string, i int) int { return endTag(s, i, clippingNames) }
