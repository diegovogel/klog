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
//   - end tags of the allowed names. The writers keep only the name; rows
//     written before that may hold junk after it, which browsers drop with
//     the tag. The token ends where a browser's tokenizer ends it, so a quote
//     that opens an attribute value in the junk carries the tag past any '>'
//     up to its closing quote, and junk whose quote is still open at the end
//     of the content fails.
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

// memoryExactStart are the memory start tags accepted byte for byte: the
// writer's names bare, plus DemoSeeder's <p>.
var memoryExactStart = func() (tags []string) {
	for _, name := range append(slices.Clip(memoryNames), "p") {
		tags = append(tags, "<"+name+">")
	}
	return tags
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

// endTag is "</name" with a name in names, any case, then ">", "/>", or
// ASCII whitespace and junk up to the '>' where a browser ends the tag (see
// endTagState). The junk holds no NUL, and a '<' in it is followed by
// whitespace, as in strip_tags' tag buffer.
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
	state := tagName
	for k := j; k < len(s); k++ {
		if s[k] == 0 || s[k] == '<' && (k+1 == len(s) || !IsSpace(s[k+1])) {
			return 0
		}
		if state = endTagState(state, s[k]); state == tagEnd {
			return k + 1 - i
		}
	}
	return 0
}

// The HTML tokenizer's states inside a tag, from tag name state on.
type tagState int

const (
	tagName tagState = iota
	beforeAttrName
	attrName
	afterAttrName
	beforeAttrValue
	doubleQuoted
	singleQuoted
	unquoted
	afterQuoted
	selfClosing
	tagEnd // the tag is emitted
)

// endTagState is the tokenizer's state after byte c. A quote opens an
// attribute value only right after '=', and a '>' inside a quoted value
// does not end the tag. Reconsumed bytes go straight to the state they land
// in. The tokenizer's whitespace has no vertical tab (a CR reaches it as LF).
func endTagState(state tagState, c byte) tagState {
	space := c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
	switch state {
	case doubleQuoted:
		if c == '"' {
			return afterQuoted
		}
		return doubleQuoted
	case singleQuoted:
		if c == '\'' {
			return afterQuoted
		}
		return singleQuoted
	case beforeAttrValue:
		switch {
		case space:
			return beforeAttrValue
		case c == '"':
			return doubleQuoted
		case c == '\'':
			return singleQuoted
		case c == '>':
			return tagEnd
		}
		return unquoted
	case unquoted:
		switch {
		case space:
			return beforeAttrName
		case c == '>':
			return tagEnd
		}
		return unquoted
	}
	switch {
	case c == '>':
		return tagEnd
	case space && (state == attrName || state == afterAttrName):
		return afterAttrName
	case space:
		return beforeAttrName
	case c == '/':
		return selfClosing
	case state == tagName:
		return tagName
	case c == '=' && (state == attrName || state == afterAttrName):
		return beforeAttrValue
	}
	return attrName
}

func memoryEndTag(s string, i int) int {
	if strings.HasPrefix(s[i:], "</p>") {
		return len("</p>")
	}
	return endTag(s, i, memoryNames)
}

func memoryStartTag(s string, i int) int {
	for _, exact := range memoryExactStart {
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
	if nameIn(name, clippingNames) && strings.HasPrefix(s[j:], ">") {
		return j + 1 - i
	}
	return selfClosedTag(s, i, clippingNames)
}

func clippingEndTag(s string, i int) int { return endTag(s, i, clippingNames) }
