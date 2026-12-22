package mail

import (
	"strings"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/sanitize"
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
	if sanitize.InRanges(r, wideRanges) {
		return 2
	}
	return 1
}
