package validate

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// validEmailValue is Laravel's email rule with no parameters: a string of at
// most 254 bytes with no CR or LF that egulias/email-validator's
// RFCValidation accepts. A file's string form is its temporary path, which
// has no "@".
func validEmailValue(val Value) bool {
	if val.Kind != KindString {
		return false
	}
	s := val.Str
	if len(s) > 254 || strings.ContainsAny(s, "\r\n") {
		return false
	}
	return rfcEmail(s)
}

// Addressable reports whether egulias' RFCValidation accepts s as it stands,
// whatever its length: an address PHP can also put on a mail.
func Addressable(s string) bool { return rfcEmail(s) }

// Token types of egulias' EmailLexer (its constants).
const (
	tEmpty        = -1
	tNul          = 0
	tHTab         = 9
	tLF           = 10
	tCR           = 13
	tSP           = 32
	tDQuote       = 34
	tOpenParen    = 40
	tCloseParen   = 41
	tComma        = 44
	tHyphen       = 45
	tDot          = 46
	tSlash        = 47
	tColon        = 58
	tSemicolon    = 59
	tLowerThan    = 60
	tGreaterThan  = 62
	tAt           = 64
	tOpenBracket  = 91
	tBackslash    = 92
	tCloseBracket = 93
	tDel          = 127
	tGeneric      = 300
	tIPv6Tag      = 301
	tInvalid      = 302
	tCRLF         = 1310
	tDoubleColon  = 5858
)

// charValue is EmailLexer::$charValue for the tokens it names. Every other
// ASCII punctuation character maps to its own code, which no parser checks
// beyond "not GENERIC".
var charValue = map[string]int{
	"(": tOpenParen, ")": tCloseParen, "[": tOpenBracket, "]": tCloseBracket,
	":": tColon, ";": tSemicolon, "@": tAt, "\\": tBackslash, "/": tSlash,
	",": tComma, ".": tDot, "\"": tDQuote, "-": tHyphen, "::": tDoubleColon,
	" ": tSP, "\t": tHTab, "\r": tCR, "\n": tLF, "\r\n": tCRLF, "IPv6": tIPv6Tag,
	"<": tLowerThan, ">": tGreaterThan,
	"{": 123, "}": 125, "'": 39, "`": 96, "*": 42, "!": 33, "&": 38, "^": 94,
	"$": 36, "%": 37, "~": 126, "|": 124, "_": 95, "=": 61, "+": 43,
	"¿": 168, "?": 63, "#": 35, "¡": 173,
}

type emailToken struct {
	value string
	typ   int
}

var nullToken = &emailToken{value: "", typ: tEmpty}

// emailLexer is egulias' EmailLexer on doctrine's AbstractLexer.
type emailLexer struct {
	tokens    []*emailToken
	position  int
	lookahead *emailToken // nil is doctrine's null
	current   *emailToken
	previous  *emailToken
	invalid   bool
}

// scan splits s as preg_split does with the lexer's pattern
// /([a-zA-Z]+[46]?)|([^\x00-\x7F])|([0-9]+)|(\r\n)|(::)|(\s+?)|(.)|[\xA0-\xff]+/iu.
// With /iu, [a-zA-Z] also matches U+017F and U+212A.
func newEmailLexer(s string) *emailLexer {
	l := &emailLexer{current: nullToken, previous: nullToken}
	isLetter := func(r rune) bool {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == 0x17F || r == 0x212A
	}
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		j := i + size
		switch {
		case isLetter(r):
			for j < len(s) {
				r2, n := utf8.DecodeRuneInString(s[j:])
				if !isLetter(r2) {
					break
				}
				j += n
			}
			if j < len(s) && (s[j] == '4' || s[j] == '6') {
				j++
			}
		case r >= 0x80:
		case isDigit(byte(r)):
			for j < len(s) && isDigit(s[j]) {
				j++
			}
		case strings.HasPrefix(s[i:], "\r\n"), strings.HasPrefix(s[i:], "::"):
			j = i + 2
		}
		v := s[i:j]
		l.tokens = append(l.tokens, &emailToken{value: v, typ: l.tokenType(v)})
		i = j
	}
	return l
}

// tokenType is EmailLexer::getType for a valid UTF-8 token.
func (l *emailLexer) tokenType(v string) int {
	if t, ok := charValue[v]; ok {
		return t
	}
	if v == "\x00" {
		return tNul
	}
	allSC := true
	for _, r := range v {
		if !symbolOrOther(r) {
			allSC = false
			break
		}
	}
	if allSC {
		l.invalid = true
		return tInvalid
	}
	return tGeneric
}

// symbolOrOther is PCRE's \p{S} or \p{C} (C includes unassigned code points).
func symbolOrOther(r rune) bool {
	if unicode.In(r, unicode.S, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs) {
		return true
	}
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.Z)
}

// moveNext is EmailLexer::moveNext over AbstractLexer::moveNext. It reports
// whether there is a token after the new current one.
func (l *emailLexer) moveNext() bool {
	l.previous = l.current
	if l.lookahead == nil {
		l.lookahead = nullToken
	}
	token := l.lookahead
	if l.position < len(l.tokens) {
		l.lookahead = l.tokens[l.position]
		l.position++
	} else {
		l.lookahead = nil
	}
	l.current = token
	return l.lookahead != nil
}

func (l *emailLexer) isNext(types ...int) bool {
	if l.lookahead == nil {
		return false
	}
	for _, t := range types {
		if l.lookahead.typ == t {
			return true
		}
	}
	return false
}

// find is EmailLexer::find: whether a token of the type comes at or after
// the lookahead.
func (l *emailLexer) find(typ int) bool {
	if l.lookahead == nil {
		return false
	}
	if l.lookahead.typ == typ {
		return true
	}
	for _, t := range l.tokens[l.position:] {
		if t.typ == typ {
			return true
		}
	}
	return false
}

func (l *emailLexer) is(t int) bool { return l.current.typ == t }

// escaped is PartParser::escaped.
func (l *emailLexer) escaped() bool {
	return l.previous.typ == tBackslash && l.current.typ != tGeneric
}

// rfcEmail is RFCValidation::isValid: EmailParser::parse finds no error.
// Warnings do not make an address invalid. The length errors it can raise
// (DomainTooLong) need more than the 254 bytes Laravel lets through.
func rfcEmail(s string) bool {
	if !utf8.ValidString(s) {
		// preg_split fails, the whole input is one token and the parser
		// finds no domain part.
		return false
	}
	l := newEmailLexer(s)
	if l.invalid {
		return false
	}
	// hasAtToken
	l.moveNext()
	l.moveNext()
	if l.is(tAt) {
		return false
	}
	if !parseLocalPart(l) {
		return false
	}
	return parseDomainPart(l)
}

// parseFWS is FoldingWhiteSpace::parse.
func parseFWS(l *emailLexer) bool {
	fws := l.is(tSP) || l.is(tHTab) || l.is(tCR) || l.is(tLF) || l.is(tCRLF)
	if l.escaped() || !fws {
		return true
	}
	previous := l.previous
	if l.is(tCRLF) && !l.isNext(tSP, tHTab) {
		return false
	}
	if l.is(tCR) {
		return false
	}
	if l.isNext(tGeneric) && previous.typ != tAt {
		return false
	}
	if l.is(tLF) || l.is(tNul) {
		return false
	}
	return true
}

func parseLocalPart(l *emailLexer) bool {
	for !l.is(tAt) && !l.is(tEmpty) {
		if l.is(tDot) && l.previous.typ == tEmpty {
			return false
		}
		if l.is(tDQuote) && !parseDoubleQuote(l) {
			return false
		}
		if (l.is(tOpenParen) || l.is(tCloseParen)) && !parseComment(l, false) {
			return false
		}
		if l.is(tDot) && (l.isNext(tDot) || l.isNext(tAt)) {
			return false
		}
		if l.is(tBackslash) && l.isNext(tGeneric) {
			return false
		}
		switch l.current.typ {
		case tComma, tCloseBracket, tOpenBracket, tGreaterThan, tLowerThan, tColon, tSemicolon, tInvalid:
			return false
		}
		if !parseFWS(l) {
			return false
		}
		l.moveNext()
	}
	return true
}

// parseDoubleQuote is DoubleQuote::parse.
func parseDoubleQuote(l *emailLexer) bool {
	checkDQuote := func() bool {
		if l.isNext(tGeneric) && l.previous.typ == tGeneric {
			return false
		}
		return l.find(tDQuote)
	}
	if !checkDQuote() {
		return false
	}
	l.moveNext()
	for !l.is(tDQuote) && !l.is(tEmpty) {
		if l.is(tBackslash) && l.isNext(tDQuote) {
			l.moveNext()
		}
		l.moveNext()
		if !l.escaped() {
			switch l.current.typ {
			case tNul, tHTab, tCR, tLF:
				return false
			}
		}
	}
	prev := l.previous
	if prev.typ == tBackslash && !checkDQuote() {
		return false
	}
	if !l.isNext(tAt) && prev.typ != tBackslash {
		return false
	}
	return true
}

// parseComment is Comment::parse with the local or the domain strategy.
func parseComment(l *emailLexer, domain bool) bool {
	opened := 0
	if l.is(tOpenParen) {
		opened++
		if !l.find(tCloseParen) {
			return false
		}
	}
	if l.is(tCloseParen) {
		return false
	}
	exit := func() bool {
		if domain {
			return !(opened == 0 && l.isNext(tDot))
		}
		return !l.isNext(tAt)
	}
	more := true
	for exit() && more {
		if l.isNext(tOpenParen) {
			opened++
		}
		if l.isNext(tCloseParen) {
			opened--
		}
		more = l.moveNext()
	}
	if opened != 0 {
		return false
	}
	if domain {
		return l.isNext(tDot)
	}
	return l.isNext(tAt)
}

// parseDomainPart is DomainPart::parse.
func parseDomainPart(l *emailLexer) bool {
	l.moveNext()
	if l.is(tDot) || l.is(tHyphen) {
		return false
	}
	if l.is(tEmpty) || (l.is(tSP) && !l.isNext(tGeneric)) {
		return false
	}
	if l.is(tAt) {
		return false
	}
	// After a domain literal too, checkEndOfDomain still runs.
	if !parseDomainLabels(l) {
		return false
	}
	prev := l.previous
	if prev.typ == tDot || prev.typ == tHyphen || l.is(tSP) {
		return false
	}
	return true
}

// parseDomainLabels is DomainPart::doParseDomainPart.
func parseDomainLabels(l *emailLexer) bool {
	hasComments := false
	label := ""
	checkLabel := func(end bool) bool {
		if l.is(tDot) || end {
			if labelTooLong(label) {
				return false
			}
			label = ""
		}
		label += l.current.value
		return true
	}
	for {
		prev := l.previous
		if l.is(tBackslash) || l.is(tSlash) {
			return false
		}
		if l.is(tOpenParen) || l.is(tCloseParen) {
			hasComments = true
			if !parseComment(l, true) {
				return false
			}
		}
		if l.is(tDot) && l.isNext(tDot) {
			return false
		}
		if l.is(tOpenBracket) {
			if !l.find(tCloseBracket) || !parseDomainLiteral(l) {
				return false
			}
			l.moveNext()
			return l.is(tEmpty)
		}
		if !checkLabel(false) {
			return false
		}
		if !parseFWS(l) {
			return false
		}
		if l.is(tOpenBracket) && prev.typ != tAt {
			return false
		}
		if l.is(tHyphen) && l.isNext(tDot) {
			return false
		}
		if l.is(tBackslash) && l.isNext(tGeneric) {
			return false
		}
		switch l.current.typ {
		case tGeneric, tHyphen, tDot:
		case tOpenParen, tCloseParen:
			if !hasComments {
				return false
			}
		default:
			return false
		}
		l.moveNext()
		if l.is(tEmpty) {
			break
		}
	}
	return checkLabel(true)
}

// parseDomainLiteral is DomainLiteral::parse, whose only errors are a NUL, a
// second "[", a CR and a backslash inside the brackets.
func parseDomainLiteral(l *emailLexer) bool {
	for {
		if l.is(tNul) {
			return false
		}
		if l.isNext(tOpenBracket) || l.isNext(tCR) {
			return false
		}
		if l.is(tBackslash) {
			return false
		}
		if l.is(tCloseBracket) {
			return true
		}
		if !l.moveNext() {
			return true
		}
	}
}

// labelTooLong is DomainPart::isLabelTooLong. The label keeps the "." before
// it (an egulias quirk), so a second or later label of 63 characters is
// already too long. A label with non-ASCII characters is measured in its
// ASCII (punycode) form, as idn_to_ascii reports it.
func labelTooLong(label string) bool {
	for i := 0; i < len(label); i++ {
		if label[i] >= 0x80 {
			for _, part := range strings.Split(label, ".") {
				if len(punycodeLabel(part)) > 63 {
					return true
				}
			}
			return false
		}
	}
	return len(label) > 63
}

// punycodeLabel is the ACE form of one label ("xn--" and RFC 3492 punycode)
// after lowercasing, an approximation of UTS #46 mapping.
func punycodeLabel(label string) string {
	label = strings.ToLower(label)
	ascii := true
	for i := 0; i < len(label); i++ {
		if label[i] >= 0x80 {
			ascii = false
			break
		}
	}
	if ascii {
		return label
	}
	const (
		base, tmin, tmax, skew, damp = 36, 1, 26, 38, 700
		initialBias, initialN        = 72, 128
	)
	runes := []rune(label)
	var out []byte
	for _, r := range runes {
		if r < 0x80 {
			out = append(out, byte(r))
		}
	}
	b := len(out)
	h := b
	if b > 0 {
		out = append(out, '-')
	}
	digit := func(d int) byte {
		if d < 26 {
			return byte('a' + d)
		}
		return byte('0' + d - 26)
	}
	adapt := func(delta, numPoints int, first bool) int {
		if first {
			delta /= damp
		} else {
			delta /= 2
		}
		delta += delta / numPoints
		k := 0
		for delta > ((base-tmin)*tmax)/2 {
			delta /= base - tmin
			k += base
		}
		return k + (base-tmin+1)*delta/(delta+skew)
	}
	n, delta, bias := initialN, 0, initialBias
	for h < len(runes) {
		m := int(^uint(0) >> 1)
		for _, r := range runes {
			if int(r) >= n && int(r) < m {
				m = int(r)
			}
		}
		delta += (m - n) * (h + 1)
		n = m
		for _, r := range runes {
			if int(r) < n {
				delta++
			}
			if int(r) == n {
				q := delta
				for k := base; ; k += base {
					t := k - bias
					if t < tmin {
						t = tmin
					} else if t > tmax {
						t = tmax
					}
					if q < t {
						break
					}
					out = append(out, digit(t+(q-t)%(base-t)))
					q = (q - t) / (base - t)
				}
				out = append(out, digit(q))
				bias = adapt(delta, h+1, h == b)
				delta = 0
				h++
			}
		}
		delta++
		n++
	}
	return "xn--" + string(out)
}
