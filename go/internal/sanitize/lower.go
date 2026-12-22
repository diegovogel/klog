package sanitize

import (
	"sort"
	"strings"
	"unicode/utf8"
)

//go:generate go run gen_tables.go

// MBStrToLower is mb_strtolower() as SearchService::buildMatchQuery calls
// it, on valid UTF-8 (its /u pattern turns anything else into no tokens
// first). Every code point maps through PHP's own table (tables.go), so the
// Unicode version is PHP's, not Go's. U+0130 becomes "i" plus U+0307.
//
// U+03A3 follows PHP's final-sigma rule: it becomes final sigma when the
// nearest character before it that is not case-ignorable is cased, and the
// nearest such character after it is not. Unlike Unicode's Final_Sigma, PHP
// skips a character that is both cased and case-ignorable, so "ʰΣ" gives "ʰσ".
func MBStrToLower(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range s {
		switch {
		case r == 'Σ':
			if sigmaIsFinal(s, i) {
				b.WriteRune('ς')
			} else {
				b.WriteRune('σ')
			}
		case r == utf8.RuneError:
			b.WriteString(s[i : i+runeLen(s, i)])
		default:
			if l, ok := lowerMap[r]; ok {
				b.WriteString(l)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func runeLen(s string, i int) int {
	_, n := utf8.DecodeRuneInString(s[i:])
	return n
}

func sigmaIsFinal(s string, i int) bool {
	before := false
	for j := i; j > 0; {
		r, n := utf8.DecodeLastRuneInString(s[:j])
		j -= n
		if !InRanges(r, ignorableRanges) {
			before = InRanges(r, casedRanges)
			break
		}
	}
	if !before {
		return false
	}
	for _, r := range s[i+len("Σ"):] {
		if !InRanges(r, ignorableRanges) {
			return !InRanges(r, casedRanges)
		}
	}
	return true
}

// InRanges reports whether r is in one of ranges, which are sorted, do not
// overlap and include both ends.
func InRanges(r rune, ranges [][2]rune) bool {
	k := sort.Search(len(ranges), func(k int) bool { return ranges[k][1] >= r })
	return k < len(ranges) && ranges[k][0] <= r
}
