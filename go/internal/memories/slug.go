package memories

import (
	"strings"
	"sync"
	"unicode/utf8"
)

// Slug is Str::slug($s) with Laravel's defaults (separator "-", language
// "en", dictionary ['@' => 'at']): Tag::findOrCreateByName keys a tag by it
// (architecture 4.5). Pinned by testdata/golden/slugs.json, D27 included
// ("!!!" slugs to "").
//
// Str::ascii comes first. Its output holds only printable ASCII and the
// bytes 0x10 and 0x13 (see toASCII), so the steps after it, whose PCRE
// patterns run in UTF mode, are done here on bytes: \pL and \pN are the
// ASCII letters and digits, and \s is ASCII whitespace.
func Slug(s string) string {
	t := toASCII(s)
	// preg_replace('![_]+!u', '-'): every run of underscores is one dash.
	t = replaceRuns(t, func(c byte) bool { return c == '_' }, "-")
	// The dictionary: '@' becomes "-at-".
	t = strings.ReplaceAll(t, "@", "-at-")
	t = asciiLower(t)
	// preg_replace('![^-\pL\pN\s]+!u', ''): keep the separator, letters,
	// digits and whitespace.
	t = replaceRuns(t, func(c byte) bool { return !(c == '-' || isAlnum(c) || isPCRESpace(c)) }, "")
	// preg_replace('![-\s]+!u', '-'): runs of separators and whitespace
	// become one separator.
	t = replaceRuns(t, func(c byte) bool { return c == '-' || isPCRESpace(c) }, "-")
	return strings.Trim(t, "-")
}

// replaceRuns replaces every maximal run of bytes in the class with repl.
func replaceRuns(s string, in func(byte) bool, repl string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if !in(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		for i < len(s) && in(s[i]) {
			i++
		}
		b.WriteString(repl)
	}
	return b.String()
}

func isAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// isPCRESpace is \s for an ASCII byte: tab, newline, vertical tab, form
// feed, carriage return and space.
func isPCRESpace(c byte) bool { return c == ' ' || '\t' <= c && c <= '\r' }

// asciiLower is mb_strtolower on an ASCII string.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// toASCII is Str::ascii($s, 'en'), voku/portable-ascii's to_ascii with
// remove_unsupported_chars on and the other flags off, as voku 2.1.1 runs
// it. "en" has a replacement map, so to_transliterate never runs.
//
// voku takes one of these paths:
//   - only printable ASCII bytes (0x20 to 0x7E): s as it is;
//   - at most 64 bytes of valid UTF-8: the map restricted to the characters
//     in s (shortMapReplace), then the clean-up;
//   - otherwise only bytes below 0x80: the clean-up;
//   - otherwise invalid UTF-8: the clean-up, which drops every byte from
//     0x80 up, valid characters included (the map never runs);
//   - otherwise: strtr with the whole map, then the clean-up.
func toASCII(s string) string {
	if s == "" || printableASCII(s) {
		return s
	}
	valid := utf8.ValidString(s)
	if len(s) <= 64 && valid {
		return cleanUp(shortMapReplace(s))
	}
	if !hasHighByte(s) || !valid {
		return cleanUp(s)
	}
	m := asciiMap()
	return cleanUp(strtr(s, m.full, m.minLen, m.maxLen))
}

// printableASCII is !preg_match('/[^\x20-\x7E]/', s): no byte outside
// 0x20 to 0x7E.
func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func hasHighByte(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

// cleanUp is to_ascii's last step: nothing when s is printable ASCII;
// else \r\n, \n, \r and \t become spaces (str_replace with arrays, one
// search after the other), then every byte REGEX_ASCII matches is removed.
// That pattern, [^\x09\x10\x13\x0A\x0D\x20-\x7E], has \x10 and \x13 where
// \x0A and \x0D were meant, so those two control bytes stay.
func cleanUp(s string) string {
	if printableASCII(s) {
		return s
	}
	for _, from := range []string{"\r\n", "\n", "\r", "\t"} {
		s = strings.ReplaceAll(s, from, " ")
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == 0x09, c == 0x10, c == 0x13, c == 0x0a, c == 0x0d, 0x20 <= c && c <= 0x7e:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// shortMapReplace is to_ascii_replace's path for valid UTF-8 of at most 64
// bytes. It lists the characters of s outside 0x20 to 0x7E, in order
// (repeats included), and replaces with strtr only the map's keys built
// from them: each such character, and each run of 2 to 5 consecutive ones
// in that list. A key holding a printable ASCII character is then never
// used, except when s has an ASCII letter followed by a combining mark
// (U+0300 to U+036F), where voku uses the whole map. With exactly one such
// character it is a plain replacement of that character.
func shortMapReplace(s string) string {
	m := asciiMap()
	var chars []string
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r < 0x20 || r > 0x7e {
			chars = append(chars, s[i:i+n])
		}
		i += n
	}
	if len(chars) == 0 {
		return s
	}
	if len(chars) == 1 {
		if repl, ok := m.full[chars[0]]; ok {
			return strings.ReplaceAll(s, chars[0], repl)
		}
		return s
	}
	if letterThenCombiningMark(s) {
		return strtr(s, m.full, m.minLen, m.maxLen)
	}
	filtered := map[string]string{}
	for span := 5; span >= 2; span-- {
		for i := 0; i+span <= len(chars); i++ {
			key := strings.Join(chars[i:i+span], "")
			if repl, ok := m.full[key]; ok {
				filtered[key] = repl
			}
		}
	}
	for _, c := range chars {
		if repl, ok := m.full[c]; ok {
			filtered[c] = repl
		}
	}
	if len(filtered) == 0 {
		return s
	}
	minLen, maxLen := keyLengths(filtered)
	return strtr(s, filtered, minLen, maxLen)
}

// letterThenCombiningMark is preg_match('/[A-Za-z][\x{0300}-\x{036F}]/u').
func letterThenCombiningMark(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		c := s[i]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			continue
		}
		if r, _ := utf8.DecodeRuneInString(s[i+1:]); 0x300 <= r && r <= 0x36f {
			return true
		}
	}
	return false
}

// strtr is PHP's strtr($s, $map) on bytes: at each position the longest
// key that matches is replaced and the scan goes on after it; replaced text
// is never scanned again.
func strtr(s string, m map[string]string, minLen, maxLen int) string {
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for pos := 0; pos+minLen <= len(s); pos++ {
		n := min(maxLen, len(s)-pos)
		for ; n >= minLen; n-- {
			if repl, ok := m[s[pos:pos+n]]; ok {
				b.WriteString(s[last:pos])
				b.WriteString(repl)
				last = pos + n
				pos = last - 1
				break
			}
		}
	}
	b.WriteString(s[last:])
	return b.String()
}

func keyLengths(m map[string]string) (minLen, maxLen int) {
	minLen = -1
	for k := range m {
		if minLen < 0 || len(k) < minLen {
			minLen = len(k)
		}
		maxLen = max(maxLen, len(k))
	}
	return minLen, maxLen
}

type replacementMap struct {
	full           map[string]string
	minLen, maxLen int
}

// asciiMap is asciiEN (ascii_en.go, generated from the golden) as a map.
var asciiMap = sync.OnceValue(func() replacementMap {
	full := make(map[string]string, len(asciiEN))
	for _, kv := range asciiEN {
		full[kv[0]] = kv[1]
	}
	minLen, maxLen := keyLengths(full)
	return replacementMap{full: full, minLen: minLen, maxLen: maxLen}
})
