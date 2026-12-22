package memories

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/validate"
)

// MatchQuery is SearchService::buildMatchQuery: the FTS5 MATCH expression of
// what the user typed, or "" when nothing in it is searchable. Every
// character but a letter, a number, "_" and white space becomes a space, so
// no quote, bracket or operator sign reaches FTS5; each token is lowercased,
// so AND, OR, NOT and NEAR stay words, and gets a prefix "*". A repeated
// token counts once: each one is matched again.
//
// Which characters are letters, numbers and spaces, and how they lowercase,
// follow PHP's tables, not Go's Unicode version.
func MatchQuery(query string) string {
	// preg_replace with /u fails on bytes that are not UTF-8, and PHP takes
	// that as no query.
	if !utf8.ValidString(query) {
		return ""
	}
	clean := strings.Map(func(r rune) rune {
		if r == '_' || unicode.Is(pcreLetterOrNumber, r) || validate.PCRESpace(r) {
			return r
		}
		return ' '
	}, query)
	// PHP splits without /u, at ASCII white space only: a no-break space or
	// an ideographic space stays inside its token.
	tokens := strings.FieldsFunc(clean, func(r rune) bool { return r < utf8.RuneSelf && sanitize.IsSpace(byte(r)) })
	seen := make(map[string]bool, len(tokens))
	terms := tokens[:0]
	for _, t := range tokens {
		if t = sanitize.MBStrToLower(t); !seen[t] {
			seen[t] = true
			terms = append(terms, t+"*")
		}
	}
	return strings.Join(terms, " ")
}
