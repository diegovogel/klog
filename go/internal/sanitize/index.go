package sanitize

import "regexp"

var (
	reAnyTag   = regexp.MustCompile(`<[^>]*>`)
	reSpaceAny = regexp.MustCompile(ws + `+`)
)

// IndexText is SearchIndexer::extractText: the searchable text of stored
// memory content. Every tag becomes a space so "hello<br>world" stays two
// words, then entities are decoded and whitespace runs collapse.
func IndexText(html string) string {
	if html == "" {
		return ""
	}
	spaced := reAnyTag.ReplaceAllString(html, " ")
	decoded := HTMLEntityDecode(spaced)
	return Trim(reSpaceAny.ReplaceAllString(decoded, " "))
}
