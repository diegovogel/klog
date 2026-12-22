package mail

import (
	"slices"
	"strings"
	"unicode/utf8"
)

//go:generate go run ../../tools/widthtable -in ../../testdata/golden/strwidth.json -out width_table.go

// limit is Laravel's Str::limit($s, n): s as it is when mb_strwidth puts it
// in n columns, else its longest start that does, without trailing white
// space, and "...".
func limit(s string, n int) string {
	columns, cut := 0, -1
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		columns += width(r)
		if columns > n && cut < 0 {
			cut = i
		}
		i += size
	}
	if cut < 0 {
		return s
	}
	return strings.TrimRight(s[:cut], " \n\r\t\v\x00") + "..."
}

// width is mb_strwidth of one code point.
func width(r rune) int {
	_, wide := slices.BinarySearchFunc(wideRanges, r, func(span [2]rune, r rune) int {
		switch {
		case span[1] < r:
			return -1
		case span[0] > r:
			return 1
		}
		return 0
	})
	if wide {
		return 2
	}
	return 1
}
