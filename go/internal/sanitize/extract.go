package sanitize

import (
	"regexp"
	"strings"
)

// The clipping extractor, WebClippingContentService::extractTitle and
// ::extractContent (after PR 49). PHP's regexes run without /u, so /i folds
// ASCII only: ci spells each letter as a class, because Go's (?i) would also
// match U+017F for "s" and U+212A for "k".

// clippingStrip is WebClippingContentService::STRIP_ELEMENTS, in order.
var clippingStrip = []string{
	"script", "style", "nav", "header", "footer",
	"aside", "noscript", "iframe", "svg", "form",
	"button", "menu",
}

// clippingNames are WebClippingContentService::ALLOWED_TAGS, in order;
// the stored-content check accepts the same names.
var clippingNames = []string{"h1", "h2", "h3", "h4", "h5", "h6", "p", "ul", "ol", "li", "br", "blockquote"}

// clippingAllow is ALLOWED_TAGS as the strip_tags allow string.
var clippingAllow = "<" + strings.Join(clippingNames, "><") + ">"

func ci(word string) string {
	var b strings.Builder
	for i := 0; i < len(word); i++ {
		c := word[i]
		if c >= 'a' && c <= 'z' {
			b.WriteString("[" + string(c-'a'+'A') + string(c) + "]")
		} else {
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

type stripPair struct{ paired, single *regexp.Regexp }

var (
	reTitle  = regexp.MustCompile(`(?s)<` + ci("title") + `[^>]*>(.*?)</` + ci("title") + `>`)
	reBody   = regexp.MustCompile(`(?s)<` + ci("body") + `[^>]*>(.*)</` + ci("body") + `>`)
	reStrips = func() []stripPair {
		var rs []stripPair
		for _, tag := range clippingStrip {
			rs = append(rs, stripPair{
				paired: regexp.MustCompile(`(?s)<` + ci(tag) + `\b[^>]*>.*?</` + ci(tag) + `>`),
				single: regexp.MustCompile(`<` + ci(tag) + `\b[^>]*/?` + ws + `*>`),
			})
		}
		return rs
	}()
	reAttributes = regexp.MustCompile(`<(\w+)` + ws + `[^>]*>`)
	reBlankLines = regexp.MustCompile(`\n` + ws + `*\n`)
	reBetween    = regexp.MustCompile(`>` + ws + `+<`)
	reEmptyOpen  = regexp.MustCompile(`<(\w+)></`)
)

// Extract runs the clipping extractor over a fetched page body. title is ""
// where PHP's is null (PHP never returns an empty title). ok is false where
// PHP's content is null.
func Extract(page []byte) (title string, content HTML, ok bool) {
	html := string(page)
	title = extractTitle(html)
	c, ok := extractContent(html)
	return title, HTML{s: c}, ok
}

func extractTitle(html string) string {
	m := reTitle.FindStringSubmatch(html)
	if m == nil {
		return ""
	}
	return Trim(HTMLEntityDecode(m[1]))
}

func extractContent(html string) (string, bool) {
	if m := reBody.FindStringSubmatch(html); m != nil {
		html = m[1]
	}
	for i, re := range reStrips {
		// Both patterns start with "<tag", any case: without one, neither
		// can match. Checked on the current html, since a removal can join
		// a new "<tag".
		if !hasTagOpen(html, clippingStrip[i]) {
			continue
		}
		html = re.paired.ReplaceAllString(html, "")
		html = re.single.ReplaceAllString(html, "")
	}
	html = StripTags(html, clippingAllow)
	html = stripAttributes(html)
	html = HTMLEntityDecode(html)
	// Encoded tags (&lt;p onclick=...&gt;) are real tags now: strip again,
	// attributes included (PR 49).
	html = StripTags(html, clippingAllow)
	html = stripAttributes(html)
	html = collapseSpace(html, false)
	html = reBlankLines.ReplaceAllString(html, "\n")
	html = reBetween.ReplaceAllString(html, "><")
	html = Trim(html)
	html = removeEmptyTags(html)
	html = Trim(html)
	return html, html != ""
}

// hasTagOpen reports whether s contains "<" followed by tag in any ASCII
// case.
func hasTagOpen(s, tag string) bool {
	for i := strings.IndexByte(s, '<'); i >= 0; {
		if rest := s[i+1:]; len(rest) >= len(tag) && equalFoldASCII(rest[:len(tag)], tag) {
			return true
		}
		next := strings.IndexByte(s[i+1:], '<')
		if next < 0 {
			return false
		}
		i += 1 + next
	}
	return false
}

// stripAttributes reduces every tag to its bare name. End tags lose what
// strip_tags copied after the name, where a browser could read a quote as an
// attribute value that runs past the content (D26).
func stripAttributes(html string) string {
	return reEndTag.ReplaceAllString(reAttributes.ReplaceAllString(html, "<$1>"), "</$1>")
}

// removeEmptyTags removes what preg_replace('/<(\w+)><\/\1>/') matches. RE2 has no
// backreferences, so the closing name is compared by hand, in one pass like
// PCRE's.
func removeEmptyTags(s string) string {
	var b strings.Builder
	pos := 0
	for pos < len(s) {
		loc := reEmptyOpen.FindStringSubmatchIndex(s[pos:])
		if loc == nil {
			break
		}
		start, afterOpen := pos+loc[0], pos+loc[1]
		name := s[pos+loc[2] : pos+loc[3]]
		if strings.HasPrefix(s[afterOpen:], name+">") {
			b.WriteString(s[pos:start])
			pos = afterOpen + len(name) + 1
			continue
		}
		// No match at this '<': PCRE tries again from the next byte.
		b.WriteString(s[pos : start+1])
		pos = start + 1
	}
	b.WriteString(s[pos:])
	return b.String()
}
