package sanitize

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The PHP side runs in the "C" locale and without PCRE's /u flag, so every
// character class here is byte-wise and ASCII-only.

// IsSpace is C isspace() in the "C" locale, which is also PCRE's \s without
// /u: space, \t, \n, \v, \f and \r. Go's regexp \s lacks \v.
func IsSpace(c byte) bool { return c == ' ' || (c >= '\t' && c <= '\r') }

// ws is IsSpace as a regexp class.
const ws = `[\t\n\v\f\r ]`

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// LowerASCII is PHP 8's strtolower(): ASCII letters only, whatever the locale.
func LowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				b[j] = lowerByte(b[j])
			}
			return string(b)
		}
	}
	return s
}

// Trim is PHP trim() with its default list " \n\r\t\v\0". It keeps \f.
// PHP 8.6 changes this list; the goldens pin the PHP version.
func Trim(s string) string { return strings.Trim(s, " \n\r\t\v\x00") }

// PHPInt is PHP 8's (int) of a string: is_numeric_string with errors
// allowed reads the leading number, after leading whitespace (" \t\n\r\v\f"),
// with an optional sign, a fraction and an exponent; a string with no
// leading number is 0. An integer too long for int64, or any number with a
// fraction or an exponent, is a float, truncated and saturated at the
// int64 range (zend_dval_to_lval_cap); an infinite one is 0.
func PHPInt(s string) int64 {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == '\v' || s[i] == '\f') {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	intStart := i
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	intDigits := i - intStart
	isFloat := false
	if i < len(s) && s[i] == '.' {
		j := i + 1
		for j < len(s) && isDigit(s[j]) {
			j++
		}
		if intDigits > 0 || j > i+1 {
			isFloat, i = true, j
		}
	}
	if intDigits == 0 && !isFloat {
		return 0
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && isDigit(s[j]) {
			for j < len(s) && isDigit(s[j]) {
				j++
			}
			isFloat, i = true, j
		}
	}
	num := s[start:i]
	if !isFloat {
		if n, err := strconv.ParseInt(num, 10, 64); err == nil {
			return n
		}
	}
	// Past the float range ParseFloat gives an infinity (and an error),
	// which PHP reads as 0, even for a plain digit string.
	f, _ := strconv.ParseFloat(num, 64)
	switch {
	case math.IsInf(f, 0) || math.IsNaN(f):
		return 0
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

// HTMLSpecialChars is htmlspecialchars($s, ENT_QUOTES, 'UTF-8'), as
// HtmlSanitizer calls it: every & is encoded (double_encode), ' becomes
// &#039;, and input that is not valid UTF-8 gives "" (no ENT_SUBSTITUTE).
func HTMLSpecialChars(s string) string {
	if !utf8.ValidString(s) {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + len(s)/8)
	for i := 0; i < len(s); i++ {
		writeSpecial(&b, s[i])
	}
	return b.String()
}

func writeSpecial(b *strings.Builder, c byte) {
	switch c {
	case '&':
		b.WriteString("&amp;")
	case '"':
		b.WriteString("&quot;")
	case '\'':
		b.WriteString("&#039;")
	case '<':
		b.WriteString("&lt;")
	case '>':
		b.WriteString("&gt;")
	default:
		b.WriteByte(c)
	}
}

// Escape is Laravel's e() (EncodedHtmlString::convert): htmlspecialchars
// with ENT_QUOTES | ENT_SUBSTITUTE, so each invalid UTF-8 sequence becomes
// U+FFFD instead of emptying the string. Blade's {{ }} prints through it.
func Escape(s string) HTML {
	var b strings.Builder
	b.Grow(len(s) + len(s)/8)
	for p := 0; p < len(s); {
		c := s[p]
		if c < 0x80 {
			writeSpecial(&b, c)
			p++
			continue
		}
		n, ok := nextUTF8(s, p)
		if ok {
			b.WriteString(s[p : p+n])
		} else {
			b.WriteString("�")
		}
		p += n
	}
	return HTML{s: b.String()}
}

func utf8Trail(c byte) bool { return c >= 0x80 && c <= 0xBF }
func utf8Lead(c byte) bool  { return c < 0x80 || (c >= 0xC2 && c <= 0xF4) }

// nextUTF8 ports the UTF-8 branch of get_next_char() in ext/standard/html.c:
// the length of the sequence at p and whether it is valid. An invalid
// sequence's length is how many bytes PHP replaces with one U+FFFD; it never
// swallows a byte that could start a valid sequence (UTR #36, 3.6.1).
func nextUTF8(s string, p int) (int, bool) {
	avail := len(s) - p
	at := func(i int) byte { return s[p+i] }
	c := at(0)
	switch {
	case c < 0x80:
		return 1, true
	case c < 0xC2:
		return 1, false
	case c < 0xE0:
		if avail < 2 {
			return 1, false
		}
		if !utf8Trail(at(1)) {
			if utf8Lead(at(1)) {
				return 1, false
			}
			return 2, false
		}
		return 2, true
	case c < 0xF0:
		if avail < 3 || !utf8Trail(at(1)) || !utf8Trail(at(2)) {
			switch {
			case avail < 2 || utf8Lead(at(1)):
				return 1, false
			case avail < 3 || utf8Lead(at(2)):
				return 2, false
			default:
				return 3, false
			}
		}
		cp := rune(c&0x0F)<<12 | rune(at(1)&0x3F)<<6 | rune(at(2)&0x3F)
		if cp < 0x800 || (cp >= 0xD800 && cp <= 0xDFFF) {
			return 3, false
		}
		return 3, true
	case c < 0xF5:
		if avail < 4 || !utf8Trail(at(1)) || !utf8Trail(at(2)) || !utf8Trail(at(3)) {
			switch {
			case avail < 2 || utf8Lead(at(1)):
				return 1, false
			case avail < 3 || utf8Lead(at(2)):
				return 2, false
			case avail < 4 || utf8Lead(at(3)):
				return 3, false
			default:
				return 4, false
			}
		}
		cp := rune(c&0x07)<<18 | rune(at(1)&0x3F)<<12 | rune(at(2)&0x3F)<<6 | rune(at(3)&0x3F)
		if cp < 0x10000 || cp > 0x10FFFF {
			return 4, false
		}
		return 4, true
	default:
		return 1, false
	}
}

// cpAllowedHTML5 is unicode_cp_is_allowed(cp, ENT_HTML5) in
// ext/standard/html.c, plus the U+000D exclusion that
// traverse_for_entities() applies to numeric references.
func cpAllowedHTML5(cp int64) bool {
	if cp == 0x0D {
		return false
	}
	return (cp >= 0x20 && cp <= 0x7E) ||
		(cp >= 0x09 && cp <= 0x0D && cp != 0x0B) ||
		(cp >= 0xA0 && cp <= 0xD7FF) ||
		(cp >= 0xE000 && cp <= 0x10FFFF && cp&0xFFFF < 0xFFFE && (cp < 0xFDD0 || cp > 0xFDEF))
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isXDigit(c byte) bool { return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') }
func isAlnum(c byte) bool  { return isDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func xdigitValue(c byte) int64 {
	switch {
	case isDigit(c):
		return int64(c - '0')
	case c >= 'a' && c <= 'f':
		return int64(c-'a') + 10
	default:
		return int64(c-'A') + 10
	}
}

// HTMLEntityDecode is html_entity_decode($s, ENT_QUOTES | ENT_HTML5, 'UTF-8')
// (traverse_for_entities() in ext/standard/html.c). Named references need
// their semicolon; numeric ones decode only to code points HTML5 allows.
func HTMLEntityDecode(s string) string {
	n := len(s)
	if strings.IndexByte(s, '&') < 0 {
		return s
	}
	at := func(i int) byte {
		if i < n {
			return s[i]
		}
		return 0
	}
	var b strings.Builder
	b.Grow(n)
	for p := 0; p < n; {
		// PHP assumes no entity is shorter than 4 bytes ("&lt;"), so an &
		// in the last 3 bytes is never decoded.
		if s[p] != '&' || p+3 >= n {
			b.WriteByte(s[p])
			p++
			continue
		}
		if s[p+1] == '#' {
			i := p + 2
			hex := at(i) == 'x' || at(i) == 'X'
			if hex {
				i++
			}
			if (hex && !isXDigit(at(i))) || (!hex && !isDigit(at(i))) {
				b.WriteByte('&')
				p++
				continue
			}
			// PHP reads the number with strtol(), which in base 16 also
			// accepts a "0x" prefix: &#x0x41; is "A".
			if hex && at(i) == '0' && (at(i+1) == 'x' || at(i+1) == 'X') && isXDigit(at(i+2)) {
				i += 2
			}
			var code int64
			overflow := false
			for ; (hex && isXDigit(at(i))) || (!hex && isDigit(at(i))); i++ {
				if overflow {
					continue
				}
				if hex {
					code = code*16 + xdigitValue(at(i))
				} else {
					code = code*10 + int64(at(i)-'0')
				}
				if code > 0x10FFFF {
					overflow = true
				}
			}
			if at(i) != ';' || overflow || !cpAllowedHTML5(code) {
				b.WriteByte('&')
				p++
				continue
			}
			b.WriteRune(rune(code))
			p = i + 1
			continue
		}
		i := p + 1
		for isAlnum(at(i)) {
			i++
		}
		if at(i) == ';' && i > p+1 {
			if dec, ok := entityTable[s[p+1:i]]; ok {
				b.WriteString(dec)
				p = i + 1
				continue
			}
		}
		b.WriteByte('&')
		p++
	}
	return b.String()
}
