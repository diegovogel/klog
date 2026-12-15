package sanitize

import "strings"

// IndexText is SearchIndexer::extractText: the searchable text of stored
// memory content. Every tag becomes a space so "hello<br>world" stays two
// words, then entities are decoded and whitespace runs collapse.
func IndexText(html string) string {
	if html == "" {
		return ""
	}
	return Trim(collapseSpace(HTMLEntityDecode(tagsToSpaces(html)), true))
}

// tagsToSpaces is preg_replace('/<[^>]*>/', ' '): each '<' up to the next
// '>' becomes one space. A '<' with no '>' after it is kept, and so is the
// rest of the string.
func tagsToSpaces(s string) string {
	var b strings.Builder
	for {
		lt := strings.IndexByte(s, '<')
		if lt < 0 {
			break
		}
		gt := strings.IndexByte(s[lt:], '>')
		if gt < 0 {
			break
		}
		b.WriteString(s[:lt])
		b.WriteByte(' ')
		s = s[lt+gt+1:]
	}
	b.WriteString(s)
	return b.String()
}

// collapseSpace replaces each run of IsSpace bytes with one space: /\s+/,
// or /[^\S\n]+/ (newlines kept) when newlines is false.
func collapseSpace(s string, newlines bool) string {
	space := func(c byte) bool { return IsSpace(c) && (newlines || c != '\n') }
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if !space(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		b.WriteByte(' ')
		for i < len(s) && space(s[i]) {
			i++
		}
	}
	return b.String()
}
