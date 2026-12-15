package sanitize

import (
	"regexp"
	"strings"
)

// memoryTags is HtmlSanitizer::ALLOWED, in its declared order (the order
// builds the strip_tags allow string).
var memoryTags = []struct {
	name  string
	attrs []string
}{
	{"strong", nil},
	{"em", nil},
	{"a", []string{"href", "target", "rel"}},
	{"br", nil},
}

var memoryAllow = func() string {
	var b strings.Builder
	for _, t := range memoryTags {
		b.WriteString("<" + t.name + ">")
	}
	return b.String()
}()

var (
	reMemoryTag  = regexp.MustCompile(`<(\w+)(` + ws + `[^>]*)?>`)
	reMemoryAttr = regexp.MustCompile(`(\w[\w-]*)=["']([^"']*)["']`)
	// /^\s*https?:\/\//i: PCRE's /i without /u folds ASCII only, while Go's
	// (?i) would let U+017F (long s) match "s", so the letters are spelled out.
	reHTTPPrefix = regexp.MustCompile(`^` + ws + `*[Hh][Tt][Tt][Pp][Ss]?://`)
)

// Memory is HtmlSanitizer::sanitize(), the write path for memory content.
// ok is false where PHP returns null (input empty after trim); PHP's null
// input is the empty string here.
func Memory(input string) (HTML, bool) {
	if Trim(input) == "" {
		return HTML{}, false
	}
	s := StripTags(input, memoryAllow)
	out := reMemoryTag.ReplaceAllStringFunc(s, func(m string) string {
		sub := reMemoryTag.FindStringSubmatch(m)
		return sanitizeTag(sub[1], sub[2])
	})
	return HTML{s: out}, true
}

func sanitizeTag(name, attrString string) string {
	tag := LowerASCII(name)
	var allowed []string
	for _, t := range memoryTags {
		if t.name == tag {
			allowed = t.attrs
		}
	}
	if len(allowed) == 0 || Trim(attrString) == "" {
		return "<" + tag + ">"
	}
	var kept []string
	for _, m := range reMemoryAttr.FindAllStringSubmatch(attrString, -1) {
		attr, value := LowerASCII(m[1]), m[2]
		ok := false
		for _, a := range allowed {
			ok = ok || a == attr
		}
		if !ok {
			continue
		}
		// Only http and https links (blocks javascript:, data: and so on).
		if attr == "href" && !reHTTPPrefix.MatchString(value) {
			continue
		}
		kept = append(kept, attr+`="`+HTMLSpecialChars(value)+`"`)
	}
	if len(kept) == 0 {
		return "<" + tag + ">"
	}
	return "<" + tag + " " + strings.Join(kept, " ") + ">"
}
