package sanitize

import "strings"

// tagFind ports php_tag_find() in ext/standard/string.c: it normalizes a tag
// buffer ("<a href=x>", "</A >") to "<a>" and reports whether that is a
// substring of the allowed set. A '/' is dropped only right after '<' or
// right before '>', so "</p>" and "<p/>" match "<p>" while "< /p>" does not.
func tagFind(tag []byte, set string) bool {
	if len(tag) == 0 {
		return false
	}
	at := func(i int) byte {
		if i >= 0 && i < len(tag) {
			return tag[i]
		}
		return 0
	}
	norm := make([]byte, 0, len(tag)+1)
	inName := false
	for t := 0; ; t++ {
		c := lowerByte(at(t))
		if c == '>' {
			break
		}
		if c == '<' {
			norm = append(norm, c)
			continue
		}
		if IsSpace(c) {
			if inName {
				break
			}
			continue
		}
		inName = true
		// t >= 1 here: tag[0] is always '<'.
		if c != '/' || (at(t-1) != '<' && at(t+1) != '>') {
			norm = append(norm, c)
		}
	}
	norm = append(norm, '>')
	return strings.Contains(set, string(norm))
}

// StripTags is strip_tags($s, $allow) with an allowed-tags string, as both
// HtmlSanitizer and the clipping extractor call it: the state machine of
// php_strip_tags_ex() in ext/standard/string.c. Kept tags are copied as
// they were written, attributes and all.
func StripTags(s, allow string) string {
	buf := s
	n := len(buf)
	// PHP walks a NUL-terminated copy, so one past the end reads as 0.
	at := func(i int) byte {
		if i >= 0 && i < n {
			return buf[i]
		}
		return 0
	}
	allow = LowerASCII(allow)
	out := make([]byte, 0, n)
	tbuf := make([]byte, 0, 64)

	const (
		stText    = 0 // outside any tag
		stTag     = 1 // inside a tag
		stPHP     = 2 // inside <? ... ?>
		stBang    = 3 // inside <! ... >
		stComment = 4 // inside <!-- ... -->
	)
	var lc, inQ byte
	depth, br, state := 0, 0, stText
	isXML := false
	toggleQuote := func(c byte) {
		if inQ == 0 {
			inQ = c
		} else if c == inQ {
			inQ = 0
		}
	}

	for p := 0; p < n; p++ {
		c := buf[p]
		switch state {
		case stText:
			switch c {
			case 0:
			case '<':
				if inQ != 0 {
					break
				}
				if IsSpace(at(p + 1)) {
					out = append(out, c)
					break
				}
				lc = '<'
				state = stTag
				tbuf = append(tbuf, '<')
			case '>':
				if depth > 0 {
					depth--
					break
				}
				if inQ != 0 {
					break
				}
				out = append(out, c)
			default:
				out = append(out, c)
			}

		case stTag:
			keep := false
			switch c {
			case 0:
			case '<':
				if inQ != 0 {
					break
				}
				if IsSpace(at(p + 1)) {
					keep = true
					break
				}
				depth++
			case '>':
				if depth > 0 {
					depth--
					break
				}
				if inQ != 0 {
					break
				}
				lc = '>'
				if isXML && at(p-1) == '-' {
					break
				}
				inQ, state, isXML = 0, stText, false
				tbuf = append(tbuf, '>')
				if tagFind(tbuf, allow) {
					out = append(out, tbuf...)
				}
				tbuf = tbuf[:0]
			case '"', '\'':
				if p != 0 {
					toggleQuote(c)
				}
				keep = true
			case '!':
				// "<!" opens a comment or declaration.
				if at(p-1) == '<' {
					state = stBang
					lc = c
				} else {
					keep = true
				}
			case '?':
				if at(p-1) == '<' {
					br = 0
					state = stPHP
				} else {
					keep = true
				}
			default:
				keep = true
			}
			if keep {
				tbuf = append(tbuf, c)
			}

		case stPHP:
			switch c {
			case '(':
				if lc != '"' && lc != '\'' {
					lc = '('
					br++
				}
			case ')':
				if lc != '"' && lc != '\'' {
					lc = ')'
					br--
				}
			case '>':
				if depth > 0 {
					depth--
					break
				}
				if inQ != 0 {
					break
				}
				if br == 0 && lc != '"' && at(p-1) == '?' {
					inQ, state = 0, stText
					tbuf = tbuf[:0]
				}
			case '"', '\'':
				if p >= 1 && buf[p-1] != '\\' {
					if lc == c {
						lc = 0
					} else if lc != '\\' {
						lc = c
					}
					if p != 0 {
						toggleQuote(c)
					}
				}
			case 'l', 'L':
				// "<?xml" is not PHP code: back to the tag state.
				if p > 4 && lowerByte(buf[p-1]) == 'm' && lowerByte(buf[p-2]) == 'x' && buf[p-3] == '?' && buf[p-4] == '<' {
					state = stTag
					isXML = true
				}
			}

		case stBang:
			switch c {
			case '>':
				if depth > 0 {
					depth--
					break
				}
				if inQ != 0 {
					break
				}
				inQ, state = 0, stText
				tbuf = tbuf[:0]
			case '"', '\'':
				if p != 0 && buf[p-1] != '\\' {
					toggleQuote(c)
				}
			case '-':
				if p >= 2 && buf[p-1] == '-' && buf[p-2] == '!' {
					state = stComment
				}
			case 'E', 'e':
				// "<!DOCTYPE" goes back to the tag state, keeping only "<".
				if p > 6 && equalFoldASCII(buf[p-6:p], "doctyp") {
					state = stTag
				}
			}

		case stComment:
			if c == '>' && inQ == 0 && p >= 2 && buf[p-1] == '-' && buf[p-2] == '-' {
				inQ, state = 0, stText
				tbuf = tbuf[:0]
			}
		}
	}
	return string(out)
}

// equalFoldASCII compares with ASCII case folding only, as the C code does.
func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if lowerByte(a[i]) != lowerByte(b[i]) {
			return false
		}
	}
	return true
}
