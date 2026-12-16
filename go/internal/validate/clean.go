package validate

import (
	"strings"
	"unicode/utf8"
)

// trimRunes are what Laravel's Str::trim strips (Str.php): PCRE's \s with
// PHP's /u (which turns on UCP: \p{Z}, \h and \v), Str::INVISIBLE_CHARACTERS,
// and trim()'s " \n\r\t\v\0".
var trimRunes = func() map[rune]bool {
	m := map[rune]bool{}
	for _, r := range []rune{
		// \s under UCP
		0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x20, 0x85, 0xA0, 0x1680, 0x180E,
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200A,
		0x2028, 0x2029, 0x202F, 0x205F, 0x3000,
		// Str::INVISIBLE_CHARACTERS
		0x0009, 0x0020, 0x00A0, 0x00AD, 0x034F, 0x061C, 0x115F, 0x1160, 0x17B4, 0x17B5, 0x180E,
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200A,
		0x200B, 0x200C, 0x200D, 0x200E, 0x200F, 0x202F, 0x205F, 0x2060, 0x2061, 0x2062, 0x2063,
		0x2064, 0x2065, 0x206A, 0x206B, 0x206C, 0x206D, 0x206E, 0x206F, 0x3000, 0x2800, 0x3164,
		0xFEFF, 0xFFA0, 0x1D159, 0x1D173, 0x1D174, 0x1D175, 0x1D176, 0x1D177, 0x1D178, 0x1D179,
		0x1D17A, 0xE0020,
		// trim()'s defaults
		0x00,
	} {
		m[r] = true
	}
	return m
}()

// Trim is Laravel's Str::trim($value): leading and trailing whitespace and
// invisible characters removed. A string that is not valid UTF-8 makes
// preg_replace fail, and Str::trim falls back to PHP's trim().
func Trim(s string) string {
	if !utf8.ValidString(s) {
		return phpTrim(s)
	}
	s = strings.TrimLeftFunc(s, func(r rune) bool { return trimRunes[r] })
	return strings.TrimRightFunc(s, func(r rune) bool { return trimRunes[r] })
}

// neverTrimmed are TrimStrings' $except, matched against the whole dotted
// key: a nested "user.password" is trimmed.
var neverTrimmed = []string{"current_password", "password", "password_confirmation"}

// Clean is Laravel's two global input middleware in order: TrimStrings (every
// string but the password fields) then ConvertEmptyStringsToNull. Apply it
// to the query and to the body separately, as TransformsRequest does, before
// merging them.
func Clean(in Input) Input {
	return cleanMap(&in, "")
}

func cleanMap(in *Input, prefix string) Input {
	out := Input{next: in.next, hasNext: in.hasNext}
	for _, e := range in.entries {
		key := prefix + e.Key
		v := e.Value
		switch v.Kind {
		case KindMap:
			if v.Map != nil {
				v = MapValue(cleanMap(v.Map, key+"."))
			}
		case KindString:
			skip := false
			for _, n := range neverTrimmed {
				if key == n {
					skip = true
				}
			}
			if !skip {
				v.Str = Trim(v.Str)
			}
			if v.Str == "" {
				v = Value{}
			}
		}
		out.Set(e.Key, v)
	}
	return out
}

// MaxKeyBytes is TransformsRequest's $maxKeyBytes.
const MaxKeyBytes = 20 << 20

// KeyBytes is what TransformsRequest::cleanArray counts for one source (the
// query, or the body): every key at every depth, each with the dotted
// prefix of its parent, so a[b][c] counts "a", "a.b" and "a.b.c". Over
// MaxKeyBytes, PHP answers PostTooLargeException's 413.
func KeyBytes(in Input) int64 { return keyBytes(&in, 0) }

func keyBytes(in *Input, prefix int) int64 {
	var n int64
	for _, e := range in.entries {
		n += int64(prefix + len(e.Key))
		if e.Value.Kind == KindMap && e.Value.Map != nil {
			n += keyBytes(e.Value.Map, prefix+len(e.Key)+1)
		}
	}
	return n
}

// OverrideMethod is the app's OverrideHttpMethod middleware for a POST's
// `_method` body value (after Clean): a string that, trimmed and uppercased,
// is PATCH, PUT or DELETE. The caller reads it only from a urlencoded or
// JSON body.
func OverrideMethod(v Value) (method string, ok bool) {
	if v.Kind != KindString {
		return "", false
	}
	m := asciiUpper(Trim(v.Str))
	switch m {
	case "PATCH", "PUT", "DELETE":
		return m, true
	}
	return "", false
}

// asciiUpper is PHP 8.2+'s strtoupper: ASCII letters only.
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}
