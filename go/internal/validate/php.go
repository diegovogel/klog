package validate

import (
	"math"
	"math/big"
	"strconv"
	"strings"
)

// phpIntKey reports whether PHP stores the array key s as an integer
// (ZEND_HANDLE_NUMERIC_STR): a canonical decimal integer in int64 range,
// without a plus sign or leading zeros, and not "-0".
func phpIntKey(s string) (int64, bool) {
	if s == "" || len(s) > 20 {
		return 0, false
	}
	digits := s
	if s[0] == '-' {
		digits = s[1:]
	}
	if digits == "" || (digits[0] == '0' && (len(digits) > 1 || s[0] == '-')) {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// phpTrimSet is what PHP's trim() strips by default (PHP 8.5).
const phpTrimSet = " \n\r\t\v\x00"

func phpTrim(s string) string { return strings.Trim(s, phpTrimSet) }

// number is a JSON number as PHP's json_decode gives it: an int when the
// literal has no fraction or exponent and fits in int64, else a float.
type number struct {
	isInt bool
	i     int64
	f     float64
}

func parseNumber(text string) number {
	if !strings.ContainsAny(text, ".eE") {
		if i, err := strconv.ParseInt(text, 10, 64); err == nil {
			return number{isInt: true, i: i}
		}
	}
	f, _ := strconv.ParseFloat(text, 64)
	return number{f: f}
}

// PHPInt reports whether v is a PHP int, a JSON number json_decode gives
// as an int (no fraction or exponent, within int64), and that int.
func PHPInt(v Value) (int64, bool) {
	if v.Kind != KindNumber {
		return 0, false
	}
	n := parseNumber(v.Str)
	return n.i, n.isInt
}

// String is PHP's (string) cast: precision 14 for a float.
func (n number) String() string {
	if n.isInt {
		return strconv.FormatInt(n.i, 10)
	}
	return phpFloatString(n.f)
}

// phpFloatString is PHP's (string) of a float: %.14G as zend_gcvt writes it,
// with ".0" added to a one-digit mantissa in exponent form ("1.0E+25").
func phpFloatString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NAN"
	case math.IsInf(f, 1):
		return "INF"
	case math.IsInf(f, -1):
		return "-INF"
	case f == 0:
		if math.Signbit(f) {
			return "-0"
		}
		return "0"
	}
	const precision = 14
	e := strconv.FormatFloat(f, 'e', precision-1, 64) // d.ddddddddddddde±XX
	mant, exp, _ := strings.Cut(e, "e")
	x, _ := strconv.Atoi(exp)
	neg := strings.HasPrefix(mant, "-")
	mant = strings.TrimPrefix(mant, "-")
	digits := strings.TrimRight(strings.Replace(mant, ".", "", 1), "0")
	if digits == "" {
		digits = "0"
	}
	decpt := x + 1
	var out string
	if decpt < -3 || decpt > precision {
		m := digits[:1] + "."
		if len(digits) > 1 {
			m += digits[1:]
		} else {
			m += "0"
		}
		sign := "+"
		if x < 0 {
			sign = "-"
			x = -x
		}
		out = m + "E" + sign + strconv.Itoa(x)
	} else if decpt <= 0 {
		out = "0." + strings.Repeat("0", -decpt) + digits
	} else if decpt >= len(digits) {
		out = digits + strings.Repeat("0", decpt-len(digits))
	} else {
		out = digits[:decpt] + "." + digits[decpt:]
	}
	if neg {
		out = "-" + out
	}
	return out
}

// PHPString is (string) $value for a scalar Value, as filter_var and
// other PHP code outside the rules cast it: a JSON number as PHP decoded
// it (a float at precision 14, so 2.0 is "2" and 1e14 is "1.0E+14"), true
// as "1", anything else as "".
func PHPString(v Value) string { return phpString(v) }

// phpString is (string) $value for a scalar Value: what in(), max on a
// string and the other string-taking rules see.
func phpString(v Value) string {
	switch v.Kind {
	case KindString:
		return v.Str
	case KindNumber:
		return parseNumber(v.Str).String()
	case KindBool:
		if v.Bool {
			return "1"
		}
	}
	return ""
}

// isNumeric is PHP 8's is_numeric: an int or float, or a numeric string
// (leading whitespace, an optional sign, digits with an optional point and
// exponent, trailing whitespace).
func isNumeric(v Value) bool {
	switch v.Kind {
	case KindNumber:
		return true
	case KindString:
		return isNumericString(v.Str)
	}
	return false
}

// numericSpace is the whitespace PHP 8 allows around a numeric string.
const numericSpace = " \t\n\r\v\f"

// isNumericString is PHP 8's numeric string: optional leading and trailing
// whitespace around a decimal integer or float, exponent allowed.
func isNumericString(s string) bool {
	s = strings.Trim(s, numericSpace)
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '+' || s[0] == '-' {
		i++
	}
	digits := 0
	for i < len(s) && isDigit(s[i]) {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		k := j
		for k < len(s) && isDigit(s[k]) {
			k++
		}
		if k == j {
			return false
		}
		i = k
	}
	return i == len(s)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// FilterInt is filter_var($value, FILTER_VALIDATE_INT) without flags, which
// reads a scalar as its string form: surrounding " \t\r\v\n" allowed, an
// optional sign, no leading zeros, within int64. ok is false where it
// returns false, for null and arrays too.
func FilterInt(v Value) (int64, bool) {
	switch v.Kind {
	case KindString, KindNumber, KindBool:
	default:
		return 0, false
	}
	s := strings.Trim(phpString(v), " \t\r\v\n")
	if s == "" {
		return 0, false
	}
	d := s
	if d[0] == '+' || d[0] == '-' {
		d = d[1:]
	}
	if d == "" {
		return 0, false
	}
	for i := 0; i < len(d); i++ {
		if !isDigit(d[i]) {
			return 0, false
		}
	}
	if d[0] == '0' && len(d) > 1 {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "+"), 10, 64)
	return n, err == nil
}

// FilterBool is filter_var($value, FILTER_VALIDATE_BOOLEAN), which is what
// Laravel's $request->boolean() returns: true only for "1", "true", "on" or
// "yes" in any ASCII case once " \t\r\v\n" is trimmed from both ends, and so
// for true, 1 and a float that prints as "1". Everything else is false,
// arrays included (filter_var's default FILTER_REQUIRE_SCALAR). It is not
// PHP's truthiness: "false", "2" and ["1"] are false here.
func FilterBool(v Value) bool {
	switch v.Kind {
	case KindString, KindNumber, KindBool:
	default:
		return false
	}
	s := []byte(strings.Trim(phpString(v), " \t\r\v\n"))
	for i, c := range s {
		if c >= 'A' && c <= 'Z' {
			s[i] = c + 'a' - 'A'
		}
	}
	switch string(s) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// bigNumber is Brick\Math's BigNumber::of: an integer, a decimal, a number
// with an exponent, or a rational "a/b".
func bigNumber(s string) (*big.Rat, bool) {
	if num, den, ok := strings.Cut(s, "/"); ok {
		n, ok1 := bigInteger(num, true)
		d, ok2 := bigInteger(den, false)
		if !ok1 || !ok2 || d.Sign() == 0 {
			return nil, false
		}
		return new(big.Rat).SetFrac(n, d), true
	}
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	digits := 0
	for i < len(s) && isDigit(s[i]) {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
			digits++
		}
	}
	if digits == 0 {
		return nil, false
	}
	mant := s[:i]
	exp := int64(0)
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		e := s[i+1:]
		d := e
		if d != "" && (d[0] == '+' || d[0] == '-') {
			d = d[1:]
		}
		if d == "" {
			return nil, false
		}
		for j := 0; j < len(d); j++ {
			if !isDigit(d[j]) {
				return nil, false
			}
		}
		n, err := strconv.ParseInt(strings.TrimPrefix(e, "+"), 10, 64)
		if err != nil {
			return nil, false
		}
		exp = n
		i = len(s)
	}
	if i != len(s) {
		return nil, false
	}
	if strings.HasSuffix(mant, ".") {
		mant += "0"
	}
	if strings.HasPrefix(strings.TrimLeft(mant, "+-"), ".") {
		mant = strings.Replace(mant, ".", "0.", 1)
	}
	r, ok := new(big.Rat).SetString(strings.TrimPrefix(mant, "+"))
	if !ok {
		return nil, false
	}
	if exp != 0 {
		if exp > 100000 || exp < -100000 {
			return nil, false
		}
		p := new(big.Int).Exp(big.NewInt(10), big.NewInt(abs64(exp)), nil)
		if exp > 0 {
			r.Mul(r, new(big.Rat).SetInt(p))
		} else {
			r.Quo(r, new(big.Rat).SetInt(p))
		}
	}
	return r, true
}

func bigInteger(s string, signed bool) (*big.Int, bool) {
	d := s
	if signed && d != "" && (d[0] == '+' || d[0] == '-') {
		d = d[1:]
	}
	if d == "" {
		return nil, false
	}
	for i := 0; i < len(d); i++ {
		if !isDigit(d[i]) {
			return nil, false
		}
	}
	n, ok := new(big.Int).SetString(strings.TrimPrefix(s, "+"), 10)
	return n, ok
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// mbStrlen is mb_strlen($s) in UTF-8: code points, with each maximal
// invalid subsequence counted as one character.
func mbStrlen(s string) int {
	n := 0
	for i := 0; i < len(s); {
		n++
		i += utf8SeqLen(s[i:])
	}
	return n
}

// utf8SeqLen is the length of the valid character at the start of s, or of
// the maximal subpart of an invalid sequence (at least one byte).
func utf8SeqLen(s string) int {
	c := s[0]
	var need int
	lo, hi := byte(0x80), byte(0xBF)
	switch {
	case c < 0x80:
		return 1
	case c >= 0xC2 && c <= 0xDF:
		need = 1
	case c == 0xE0:
		need, lo = 2, 0xA0
	case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
		need = 2
	case c == 0xED:
		need, hi = 2, 0x9F
	case c == 0xF0:
		need, lo = 3, 0x90
	case c >= 0xF1 && c <= 0xF3:
		need = 3
	case c == 0xF4:
		need, hi = 3, 0x8F
	default:
		return 1
	}
	i := 1
	for ; i <= need; i++ {
		if i >= len(s) {
			return i
		}
		b := s[i]
		if i == 1 {
			if b < lo || b > hi {
				return i
			}
		} else if b < 0x80 || b > 0xBF {
			return i
		}
	}
	return i
}
