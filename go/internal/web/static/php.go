package static

import (
	"strings"
	"unicode/utf8"
)

// AppendJSONString appends json_encode of s to b. escape is PHP's default
// flags (slashes escaped, non-ASCII as \uXXXX, surrogate pairs past the
// BMP); without it, JSON_UNESCAPED_SLASHES and JSON_UNESCAPED_UNICODE,
// which still escape U+2028 and U+2029. Invalid UTF-8 is written as
// U+FFFD, where PHP would fail the whole encoding.
func AppendJSONString(b []byte, s string, escape bool) []byte {
	const hexDigits = "0123456789abcdef"
	u4 := func(r rune) {
		b = append(b, '\\', 'u')
		for shift := 12; shift >= 0; shift -= 4 {
			b = append(b, hexDigits[(r>>shift)&15])
		}
	}
	b = append(b, '"')
	for _, r := range s {
		switch {
		case r == '"':
			b = append(b, `\"`...)
		case r == '\\':
			b = append(b, `\\`...)
		case r == '/':
			if escape {
				b = append(b, `\/`...)
			} else {
				b = append(b, '/')
			}
		case r == '\b':
			b = append(b, `\b`...)
		case r == '\f':
			b = append(b, `\f`...)
		case r == '\n':
			b = append(b, `\n`...)
		case r == '\r':
			b = append(b, `\r`...)
		case r == '\t':
			b = append(b, `\t`...)
		case r < 0x20:
			u4(r)
		case r < utf8.RuneSelf:
			b = append(b, byte(r))
		case r == 0x2028 || r == 0x2029:
			u4(r)
		case !escape:
			b = utf8.AppendRune(b, r)
		case r > 0xFFFF:
			r -= 0x10000
			u4(0xD800 + r>>10)
			u4(0xDC00 + r&0x3FF)
		default:
			u4(r)
		}
	}
	return append(b, '"')
}

// RawURLEncode is PHP's rawurlencode, except that the bytes in keep are
// left as they are.
func RawURLEncode(s, keep string) string {
	const hexDigits = "0123456789ABCDEF"
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '_', c == '.', c == '~', strings.IndexByte(keep, c) >= 0:
			b = append(b, c)
		default:
			b = append(b, '%', hexDigits[c>>4], hexDigits[c&15])
		}
	}
	return string(b)
}
