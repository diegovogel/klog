package validate

import (
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Rule is one validation rule. The rules are this package's values and
// constructors, named after Laravel's string rules.
type Rule interface{ spec() ruleSpec }

// ruleSpec is a rule as Laravel's Validator sees it: its studly name, which
// decides implicitness, size messages and the message key, and its string
// parameters, which the message replacers use.
type ruleSpec struct {
	name   string
	params []string
	check  func(v *Validator, a attribute, val Value, params []string) bool
	// password is the minimum length of Laravel's Password rule object, which
	// runs a sub-validator instead of check.
	password int
	isObject bool
}

func (r ruleSpec) spec() ruleSpec { return r }

func simple(name string, check func(v *Validator, a attribute, val Value, params []string) bool, params ...string) Rule {
	return ruleSpec{name: name, params: params, check: check}
}

func pass(*Validator, attribute, Value, []string) bool { return true }

// The rules without parameters.
var (
	Required  Rule = simple("Required", func(_ *Validator, _ attribute, val Value, _ []string) bool { return requiredValue(val) })
	Sometimes Rule = simple("Sometimes", pass)
	Nullable  Rule = simple("Nullable", pass)
	Bail      Rule = simple("Bail", pass)
	String    Rule = simple("String", func(_ *Validator, _ attribute, val Value, _ []string) bool { return val.Kind == KindString })
	Email     Rule = simple("Email", func(_ *Validator, _ attribute, val Value, _ []string) bool { return validEmailValue(val) })
	Boolean   Rule = simple("Boolean", func(_ *Validator, _ attribute, val Value, _ []string) bool { return booleanValue(val) })
	Integer   Rule = simple("Integer", func(_ *Validator, _ attribute, val Value, _ []string) bool { return integerValue(val) })
	Numeric   Rule = simple("Numeric", func(_ *Validator, _ attribute, val Value, _ []string) bool { return isNumeric(val) })
	Array     Rule = simple("Array", func(_ *Validator, _ attribute, val Value, _ []string) bool { return val.Kind == KindMap })
	Confirmed Rule = simple("Confirmed", func(v *Validator, a attribute, val Value, _ []string) bool {
		other, _ := v.data.walkSegs(confirmationSegs(a.segs))
		return identical(val, other)
	})
	Date Rule = simple("Date", func(_ *Validator, _ attribute, val Value, _ []string) bool {
		if val.Kind != KindString && val.Kind != KindNumber {
			return false
		}
		return validDate(phpString(val))
	})
	UUID Rule = simple("Uuid", func(_ *Validator, _ attribute, val Value, _ []string) bool {
		return val.Kind == KindString && uuidRE.MatchString(val.Str)
	})
	File Rule = simple("File", func(_ *Validator, _ attribute, val Value, _ []string) bool { return validFile(val) })
)

// Max is max:n, Min min:n, Between between:min,max and Size size:n: a
// number's value with Numeric or Integer, an array's count, a file's size in
// kilobytes, else a string's length in characters.
func Max(n int64) Rule  { return sizeRule("Max", n) }
func Min(n int64) Rule  { return sizeRule("Min", n) }
func Size(n int64) Rule { return sizeRule("Size", n) }
func Between(min, max int64) Rule {
	return simple("Between", func(v *Validator, a attribute, val Value, p []string) bool {
		size, ok := v.size(a, val)
		if !ok {
			return false
		}
		lo, ok1 := bigNumber(p[0])
		hi, ok2 := bigNumber(p[1])
		return ok1 && ok2 && size.Cmp(lo) >= 0 && size.Cmp(hi) <= 0
	}, strconv.FormatInt(min, 10), strconv.FormatInt(max, 10))
}

func sizeRule(name string, n int64) Rule {
	return simple(name, func(v *Validator, a attribute, val Value, p []string) bool {
		if name == "Max" && val.Kind == KindFile && val.File != nil && val.File.Err != nil {
			return false
		}
		size, ok := v.size(a, val)
		if !ok {
			return false
		}
		limit, ok := bigNumber(p[0])
		if !ok {
			return false
		}
		switch c := size.Cmp(limit); name {
		case "Max":
			return c <= 0
		case "Min":
			return c >= 0
		default:
			return c == 0
		}
	}, strconv.FormatInt(n, 10))
}

// In is in:values: the value's string form is one of them; an array passes
// when it also has the Array rule and every element is one of them.
func In(values ...string) Rule {
	return simple("In", func(v *Validator, a attribute, val Value, p []string) bool {
		if val.Kind == KindMap && v.hasRule(a, "Array") {
			for _, e := range val.Map.entries {
				if e.Value.Kind == KindMap || !inList(e.Value, p) {
					return false
				}
			}
			return true
		}
		return val.Kind != KindMap && inList(val, p)
	}, values...)
}

func inList(val Value, list []string) bool {
	if val.Kind == KindFile {
		return false // (string) of a file is its temporary path
	}
	return slices.Contains(list, phpString(val))
}

// DateFormat is date_format:format (see dateFormatMatches for the format
// characters it knows).
func DateFormat(format string) Rule {
	return simple("DateFormat", func(_ *Validator, _ attribute, val Value, p []string) bool {
		if val.Kind != KindString && !isNumeric(val) {
			return false
		}
		return dateFormatMatches(p[0], phpString(val))
	}, format)
}

// BeforeOrEqual is before_or_equal:ref, AfterOrEqual after_or_equal:ref,
// Before before:ref and After after:ref. ref is a relative word ("today",
// "now", "tomorrow", "yesterday", which need Clock), a date, or another
// field's name.
func BeforeOrEqual(ref string) Rule { return dateRule("BeforeOrEqual", ref, "<=") }
func AfterOrEqual(ref string) Rule  { return dateRule("AfterOrEqual", ref, ">=") }
func Before(ref string) Rule        { return dateRule("Before", ref, "<") }
func After(ref string) Rule         { return dateRule("After", ref, ">") }

func dateRule(name, ref, op string) Rule {
	return simple(name, func(v *Validator, a attribute, val Value, p []string) bool {
		if val.Kind != KindString && !isNumeric(val) {
			return false
		}
		other, ok := v.timestamp(StringValue(p[0]))
		if !ok {
			ov, _ := v.data.walkSegs(strings.Split(p[0], "."))
			other, ok = v.timestamp(ov)
		}
		first, firstOK := v.timestamp(val)
		return comparePHP(first, firstOK, other, ok, op)
	}, ref)
}

// timestamp is getDateTimestamp: the Unix time Carbon::parse gives, or none.
// Carbon takes a number that is not a string (a JSON number) as that Unix
// time, so 20260105 is in 1970.
func (v *Validator) timestamp(val Value) (int64, bool) {
	if val.Kind != KindString && !isNumeric(val) {
		return 0, false
	}
	if val.Kind == KindNumber {
		return numberTimestamp(val)
	}
	s := phpString(val)
	if t, ok := relativeDate(s, v.clock()); ok {
		return t.Unix(), true
	}
	if d, ok := parseDate(s); ok {
		return d.at.Unix(), true
	}
	return 0, false
}

// numberTimestamp is the second a JSON number names; no date can be read
// from one too large for an int64.
func numberTimestamp(val Value) (int64, bool) {
	f, err := strconv.ParseFloat(val.Str, 64)
	if err != nil || math.Abs(f) >= 1<<62 {
		return 0, false
	}
	return int64(math.Floor(f)), true
}

func (v *Validator) clock() time.Time {
	if v.now.IsZero() {
		panic("validate: a relative date rule needs Validator.Clock")
	}
	return v.now
}

// comparePHP is PHP's comparison of two timestamps where either may be null:
// null against an int compares as booleans (null is false, 0 is false).
func comparePHP(a int64, aOK bool, b int64, bOK bool, op string) bool {
	if aOK && bOK {
		switch op {
		case "<":
			return a < b
		case ">":
			return a > b
		case "<=":
			return a <= b
		}
		return a >= b
	}
	ab, bb := aOK && a != 0, bOK && b != 0
	x, y := 0, 0
	if ab {
		x = 1
	}
	if bb {
		y = 1
	}
	switch op {
	case "<":
		return x < y
	case ">":
		return x > y
	case "<=":
		return x <= y
	}
	return x >= y
}

// Regex is regex:pattern, with a Go pattern. The value must be a string or
// a number.
func Regex(re *regexp.Regexp) Rule {
	return simple("Regex", func(_ *Validator, _ attribute, val Value, _ []string) bool {
		if val.Kind != KindString && !isNumeric(val) {
			return false
		}
		return re.MatchString(phpString(val))
	}, re.String())
}

// URL is url, or url:protocols (Str::isUrl).
func URL(protocols ...string) Rule {
	re := urlPattern(protocols)
	return simple("Url", func(_ *Validator, _ attribute, val Value, _ []string) bool {
		return val.Kind == KindString && utf8.ValidString(val.Str) && re.MatchString(val.Str)
	}, protocols...)
}

// RequiredWith is required_with:fields: required when any of the fields is
// present and not empty.
func RequiredWith(fields ...string) Rule {
	return simple("RequiredWith", func(v *Validator, _ attribute, val Value, p []string) bool {
		for _, f := range p {
			other, _ := v.data.walkSegs(strings.Split(f, "."))
			if requiredValue(other) {
				return requiredValue(val)
			}
		}
		return true
	}, fields...)
}

// RequiredIf is Rule::requiredIf(cond): required when cond holds, else no
// rule at all.
func RequiredIf(cond bool) Rule {
	if cond {
		return Required
	}
	return ruleSpec{}
}

// MimeTypes is mimetypes:types: a valid upload whose sniffed type
// (UploadedFile.Type) is listed, or whose "type/*" is, and whose client
// file name does not end in a PHP extension (unless "php" is listed).
func MimeTypes(types ...string) Rule {
	return simple("Mimetypes", func(_ *Validator, _ attribute, val Value, p []string) bool {
		if !validFile(val) {
			return false
		}
		if !slices.Contains(p, "php") {
			switch strings.ToLower(phpTrim(ClientExtension(val.File.ClientName))) {
			case "php", "php3", "php4", "php5", "php7", "php8", "phtml", "phar":
				return false
			}
		}
		t := val.File.Type
		major, _, _ := strings.Cut(t, "/")
		return slices.Contains(p, t) || slices.Contains(p, major+"/*")
	}, types...)
}

// ClientExtension is UploadedFile::getClientOriginalExtension: the
// extension of what follows the last "/" or "\" of the client's name.
func ClientExtension(name string) string {
	return PathExtension(name[strings.LastIndexAny(name, `/\`)+1:])
}

// PathExtension is pathinfo($path, PATHINFO_EXTENSION): what follows the
// last "." of the base name (php_basename: after the last "/", trailing
// slashes ignored); "" without one.
func PathExtension(path string) string {
	path = strings.TrimRight(path, "/")
	base := path[strings.LastIndexByte(path, '/')+1:]
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		return base[i+1:]
	}
	return ""
}

// Exists is exists:table,column, Unique unique:table,column and
// CurrentPassword current_password, each with the lookup done by found.
// Exists and Unique run only when the field has no message yet, as in
// Laravel.
func Exists(found func(Value) bool) Rule {
	return simple("Exists", func(_ *Validator, _ attribute, val Value, _ []string) bool { return found(val) })
}

// Unique passes when free reports the value is not taken.
func Unique(free func(Value) bool) Rule {
	return simple("Unique", func(_ *Validator, _ attribute, val Value, _ []string) bool { return free(val) })
}

// CurrentPassword passes when matches reports the value is the signed-in
// user's password. In PHP a non-string value is a TypeError (a 500); the
// caller decides what matches does with one.
func CurrentPassword(matches func(Value) bool) Rule {
	return simple("CurrentPassword", func(_ *Validator, _ attribute, val Value, _ []string) bool { return matches(val) })
}

// Password is Password::min(n): a rule object whose messages come from a
// sub-validator running string and min:n on the same field.
func Password(min int) Rule {
	return ruleSpec{name: "Illuminate\\Validation\\Rules\\Password", password: min, isObject: true}
}

var uuidRE = regexp.MustCompile(`^[\da-fA-F]{8}-[\da-fA-F]{4}-[\da-fA-F]{4}-[\da-fA-F]{4}-[\da-fA-F]{12}$`)

// requiredValue is validateRequired.
func requiredValue(val Value) bool {
	switch val.Kind {
	case KindNull:
		return false
	case KindString:
		return phpTrim(val.Str) != ""
	case KindMap:
		return val.Map != nil && val.Map.Len() > 0
	}
	return true
}

func booleanValue(val Value) bool {
	switch val.Kind {
	case KindBool:
		return true
	case KindString:
		return val.Str == "0" || val.Str == "1"
	case KindNumber:
		n := parseNumber(val.Str)
		return n.isInt && (n.i == 0 || n.i == 1)
	}
	return false
}

// integerValue is filter_var($value, FILTER_VALIDATE_INT) !== false.
func integerValue(val Value) bool {
	_, ok := FilterInt(val)
	return ok
}

func validFile(val Value) bool {
	return val.Kind == KindFile && val.File != nil && val.File.Err == nil
}

// identical is PHP's ===.
func identical(a, b Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case KindString:
		return a.Str == b.Str
	case KindBool:
		return a.Bool == b.Bool
	case KindNumber:
		x, y := parseNumber(a.Str), parseNumber(b.Str)
		if x.isInt != y.isInt {
			return false
		}
		if x.isInt {
			return x.i == y.i
		}
		return x.f == y.f
	case KindMap:
		if a.Map.Len() != b.Map.Len() {
			return false
		}
		for i, e := range a.Map.entries {
			f := b.Map.entries[i]
			if e.Key != f.Key || !identical(e.Value, f.Value) {
				return false
			}
		}
		return true
	case KindFile:
		return a.File == b.File
	}
	return true
}

func confirmationSegs(segs []string) []string {
	out := append([]string(nil), segs...)
	out[len(out)-1] += "_confirmation"
	return out
}

// size is getSize, as a number brick/math can compare, or false where
// brick/math throws (the rule then fails).
func (v *Validator) size(a attribute, val Value) (*big.Rat, bool) {
	var s string
	switch {
	case isNumeric(val) && v.hasRule(a, numericRules...):
		if val.Kind == KindString {
			s = phpTrim(val.Str)
		} else {
			s = phpString(val)
		}
		// ensureExponentWithinAllowedRange: the exponent after the first
		// "e" (else "E") must be within 1000.
		i := strings.IndexByte(s, 'e')
		if i < 0 {
			i = strings.IndexByte(s, 'E')
		}
		if i >= 0 {
			if scale := phpIntval(s[i+1:]); scale > 1000 || scale < -1000 {
				return nil, false
			}
		}
	case val.Kind == KindMap:
		s = strconv.Itoa(val.Map.Len())
	case val.Kind == KindFile:
		size := int64(0)
		if val.File != nil {
			size = val.File.Size
		}
		s = phpFloatString(float64(size) / 1024)
	default:
		s = strconv.Itoa(mbStrlen(phpString(val)))
	}
	return bigNumber(s)
}

// phpIntval is (int) of a string: its leading integer, saturated.
func phpIntval(s string) int64 {
	s = strings.TrimLeft(s, " \t\n\r\v\f")
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(s[:i], "+"), 10, 64)
	if err != nil {
		if strings.HasPrefix(s, "-") && i > 1 {
			return -1 << 63
		}
		if i > 0 && s[:i] != "-" && s[:i] != "+" {
			return 1<<63 - 1
		}
		return 0
	}
	return n
}
