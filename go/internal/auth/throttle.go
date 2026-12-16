package auth

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/sanitize"
)

//go:generate go run ../../tools/translit -in ../../testdata/golden/throttle_keys.json -out translit_table.go

// ThrottleKey is LoginRequest::throttleKey:
// Str::transliterate(Str::lower($email).'|'.$ip). The lowercase is PHP's
// mb_strtolower table (U+0130, final sigma), never strings.ToLower.
func ThrottleKey(email, ip string) string {
	return transliterate(sanitize.MBStrToLower(email) + "|" + ip)
}

// transliterate is Str::transliterate($s) (voku's ASCII::to_transliterate
// with unknown '?' and strict off) as it treats any string: a string voku
// calls ASCII (tab, LF, CR, U+0010, U+0013 and printable ASCII: its pattern
// has \x10 and \x13 where \x0A and \x0D were meant) is returned as it is.
// Any other string has its control characters removed except tab, LF and
// CR, U+0010 and U+0013 included, and each other character replaced by what
// voku maps it to on its own (translitTable). Bytes that are not UTF-8 are
// dropped, as voku's clean() drops them; the login's email rule refuses
// them before a key is made.
func transliterate(s string) string {
	if vokuASCII(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		switch {
		case r == utf8.RuneError && n == 1:
		case r < utf8.RuneSelf:
			if r == '\t' || r == '\n' || r == '\r' || r >= 0x20 && r < 0x7F {
				b.WriteByte(byte(r))
			}
		default:
			b.WriteString(translitRune(r))
		}
	}
	return b.String()
}

// vokuASCII is ASCII::$REGEX_ASCII finding nothing: every byte is tab, LF,
// CR, 0x10, 0x13 or printable ASCII.
func vokuASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 0x20 && c < 0x7F, c == '\t', c == '\n', c == '\r', c == 0x10, c == 0x13:
		default:
			return false
		}
	}
	return true
}

// translitRange is a run of code points voku maps to the same text.
type translitRange struct {
	lo, hi rune
	out    string
}

// translitRune is voku's mapping of one code point from U+0080; one the
// table lacks (mb_strtolower never produces it) is voku's unknown, "?".
func translitRune(r rune) string {
	i := sort.Search(len(translitTable), func(i int) bool { return translitTable[i].hi >= r })
	if i < len(translitTable) && translitTable[i].lo <= r {
		return translitTable[i].out
	}
	return "?"
}
