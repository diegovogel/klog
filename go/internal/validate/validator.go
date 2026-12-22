package validate

import (
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Validator is Laravel's Validator over one input: fields and their rules,
// validated in the order Laravel uses, with Laravel's English messages.
type Validator struct {
	data   Input
	fields []field
	attrs  map[string]string
	msgs   map[string]string
	now    time.Time

	ran    bool
	errs   Errors
	failed map[string][]string // cleaned attribute to the rules that failed
	rules  map[string][]ruleSpec
	order  []attribute
	// implicit maps a wildcard field to its expanded attribute keys.
	implicit map[string][]string
}

type field struct {
	key   string
	rules []ruleSpec
}

// attribute is one field to validate. segs are the input keys on its path;
// key is Laravel's internal name for it (a '.' or '*' inside a key escaped);
// name is the name messages use (Laravel's replacePlaceholderInString).
type attribute struct {
	segs []string
	key  string
	name string
}

// dotPlaceholder stands for a '.' inside an input key, as Laravel's random
// dotPlaceholder does. It holds bytes no form or JSON body can send.
const dotPlaceholder = "\xff\x00\xfe"

func newAttribute(segs []string) attribute {
	esc := make([]string, len(segs))
	for i, s := range segs {
		s = strings.ReplaceAll(s, ".", dotPlaceholder)
		esc[i] = strings.ReplaceAll(s, "*", "__asterisk__")
	}
	key := strings.Join(esc, ".")
	name := strings.ReplaceAll(strings.ReplaceAll(key, dotPlaceholder, "."), "__asterisk__", "*")
	return attribute{segs: segs, key: key, name: name}
}

// New starts a validator over in.
func New(in Input) *Validator {
	return &Validator{data: in.Clone()}
}

// Attributes sets custom attribute names (FormRequest::attributes), keyed
// by field name or a "*" pattern.
func (v *Validator) Attributes(m map[string]string) { v.attrs = m; v.ran = false }

// Messages sets custom messages (FormRequest::messages), keyed
// "field.rule", "rule" or "field", where field may hold "*". Laravel
// tries them in definition order; here an exact key is tried before a
// pattern, then in sorted order, which no form of the app can tell apart.
func (v *Validator) Messages(m map[string]string) { v.msgs = m; v.ran = false }

// Clock sets the time relative date rules ("today") read.
func (v *Validator) Clock(now time.Time) { v.now = now; v.ran = false }

// Field adds rules for key, a dot path; a last segment "*" applies them to
// each element of the array at the rest of the path.
func (v *Validator) Field(key string, rules ...Rule) {
	specs := make([]ruleSpec, len(rules))
	for i, r := range rules {
		specs[i] = r.spec()
	}
	if strings.Contains(strings.TrimSuffix(key, ".*"), "*") {
		panic("validate: only a final \".*\" wildcard is supported: " + key)
	}
	v.fields = append(v.fields, field{key: key, rules: specs})
	v.ran = false
}

// Errors validates (once) and returns the messages.
func (v *Validator) Errors() Errors {
	if !v.ran {
		v.run()
	}
	out := Errors{keys: append([]string(nil), v.errs.keys...), messages: map[string][]string{}}
	for k, m := range v.errs.messages {
		out.messages[k] = append([]string(nil), m...)
	}
	return out
}

// Fails reports whether any rule failed.
func (v *Validator) Fails() bool { return !v.Errors().Empty() }

// explode is ValidationRuleParser::explode: explicit fields keep their
// place, and each wildcard field's expansions are appended after them.
func (v *Validator) explode() {
	v.rules = map[string][]ruleSpec{}
	v.order = nil
	v.implicit = map[string][]string{}
	add := func(a attribute, rules []ruleSpec) {
		if _, ok := v.rules[a.key]; !ok {
			v.order = append(v.order, a)
		}
		v.rules[a.key] = append(v.rules[a.key], rules...)
	}
	var wild []field
	for _, f := range v.fields {
		if strings.HasSuffix(f.key, ".*") {
			wild = append(wild, f)
			// Holds the place a later explicit key with the same name
			// would take; Laravel unsets the wildcard key.
			continue
		}
		add(newAttribute(strings.Split(f.key, ".")), f.rules)
	}
	for _, f := range wild {
		prefix := strings.Split(strings.TrimSuffix(f.key, ".*"), ".")
		for _, k := range v.wildcardKeys(prefix) {
			a := newAttribute(append(append([]string(nil), prefix...), k))
			v.implicit[f.key] = append(v.implicit[f.key], a.key)
			add(a, f.rules)
		}
	}
}

// wildcardKeys are the element keys "prefix.*" expands to, in Laravel's
// order (ValidationData::initializeAndGatherData, then the match in
// explodeWildcardRules): first the elements that are not non-empty arrays,
// as Arr::dot lists them, then the non-empty arrays, appended by
// extractValuesForWildcards. A non-empty array under the key "" is left out.
func (v *Validator) wildcardKeys(prefix []string) []string {
	val, ok := v.data.walkSegs(prefix)
	if !ok || val.Kind != KindMap || val.Map == nil {
		return nil
	}
	var leaves, arrays []string
	for _, e := range val.Map.entries {
		if e.Value.Kind == KindMap && e.Value.Map != nil && e.Value.Map.Len() > 0 {
			if e.Key != "" {
				arrays = append(arrays, e.Key)
			}
			continue
		}
		leaves = append(leaves, e.Key)
	}
	return append(leaves, arrays...)
}

// walkSegs follows raw keys through nested maps.
func (in *Input) walkSegs(segs []string) (Value, bool) {
	cur := in
	for i, seg := range segs {
		v, ok := cur.lookup(seg)
		if !ok {
			return Value{}, false
		}
		if i == len(segs)-1 {
			return v, true
		}
		if v.Kind != KindMap {
			return Value{}, false
		}
		cur = v.Map
	}
	return Value{}, false
}

func (v *Validator) run() {
	v.explode()
	v.errs = Errors{}
	v.failed = map[string][]string{}
	for _, a := range v.order {
		for _, r := range v.rules[a.key] {
			v.validateAttribute(a, r)
			if v.shouldStop(a) {
				break
			}
		}
	}
	v.ran = true
}

var implicitRules = []string{
	"Accepted", "AcceptedIf", "Declined", "DeclinedIf", "Filled", "Missing", "MissingIf",
	"MissingUnless", "MissingWith", "MissingWithAll", "Present", "PresentIf", "PresentUnless",
	"PresentWith", "PresentWithAll", "Required", "RequiredIf", "RequiredIfAccepted",
	"RequiredIfDeclined", "RequiredUnless", "RequiredWith", "RequiredWithAll", "RequiredWithout",
	"RequiredWithoutAll",
}

var fileRules = []string{"Between", "Dimensions", "Extensions", "File", "Image", "Max", "Mimes", "Mimetypes", "Min", "Size"}

var numericRules = []string{"Numeric", "Integer", "Decimal"}

var sizeRules = []string{"Size", "Between", "Min", "Max", "Gt", "Lt", "Gte", "Lte"}

func (v *Validator) hasRule(a attribute, names ...string) bool {
	for _, r := range v.rules[a.key] {
		if slices.Contains(names, r.name) {
			return true
		}
	}
	return false
}

func isImplicit(r ruleSpec) bool { return slices.Contains(implicitRules, r.name) }

// validateAttribute is Validator::validateAttribute.
func (v *Validator) validateAttribute(a attribute, r ruleSpec) {
	if r.name == "" {
		return
	}
	val, present := v.data.walkSegs(a.segs)
	if val.Kind == KindFile && val.File != nil && val.File.Err != nil &&
		(v.hasRule(a, fileRules...) || v.hasRule(a, implicitRules...)) {
		v.addFailure(a, "uploaded", nil)
		return
	}
	if !v.validatable(r, a, val, present) {
		return
	}
	if r.isObject {
		v.validatePassword(a, r)
		return
	}
	if !r.check(v, a, val, r.params) {
		v.addFailure(a, r.name, r.params)
	}
}

// validatable is Validator::isValidatable.
func (v *Validator) validatable(r ruleSpec, a attribute, val Value, present bool) bool {
	implicit := isImplicit(r)
	// presentOrRuleIsImplicit, with PHP's trim()
	if val.Kind == KindString && phpTrim(val.Str) == "" {
		if !implicit {
			return false
		}
	} else if !present && !implicit {
		return false
	}
	// passesOptionalCheck: Arr::dot of the value has the attribute, or it
	// is a top-level key.
	if v.hasRule(a, "Sometimes") {
		nonEmptyArray := val.Kind == KindMap && val.Map != nil && val.Map.Len() > 0
		if !present || (nonEmptyArray && len(a.segs) > 1) {
			return false
		}
	}
	// isNotNullIfMarkedAsNullable
	if !implicit && v.hasRule(a, "Nullable") && present && val.Kind == KindNull {
		return false
	}
	// hasNotFailedPreviousRuleIfPresenceRule: Laravel asks the message bag
	// with the internal name, which differs from the message key when an
	// input key holds '.' or '*'.
	if (r.name == "Unique" || r.name == "Exists") && v.errs.Has(a.key) {
		return false
	}
	return true
}

// shouldStop is Validator::shouldStopValidating.
func (v *Validator) shouldStop(a attribute) bool {
	if v.hasRule(a, "Bail") {
		return v.errs.Has(a.name)
	}
	failed := v.failed[a.name]
	if slices.Contains(failed, "uploaded") {
		return true
	}
	if !v.hasRule(a, implicitRules...) {
		return false
	}
	for _, f := range failed {
		if slices.Contains(implicitRules, f) {
			return true
		}
	}
	return false
}

func (v *Validator) addFailure(a attribute, rule string, params []string) {
	msg := v.makeReplacements(v.message(a, rule), a, rule, params)
	v.errs.Add(a.name, msg)
	v.failed[a.name] = append(v.failed[a.name], rule)
}

// validatePassword is Password::passes through validateUsingCustomRule: a
// sub-validator runs string and min on the field, and each of its messages
// is added under the field.
func (v *Validator) validatePassword(a attribute, r ruleSpec) {
	sub := &Validator{data: v.data, attrs: v.attrs, msgs: v.msgs, now: v.now}
	sub.fields = []field{{rules: []ruleSpec{String.spec(), Min(int64(r.password)).spec()}}}
	sub.rules = map[string][]ruleSpec{a.key: sub.fields[0].rules}
	sub.order = []attribute{a}
	sub.implicit = map[string][]string{}
	sub.errs = Errors{}
	sub.failed = map[string][]string{}
	for _, sr := range sub.rules[a.key] {
		sub.validateAttribute(a, sr)
		if sub.shouldStop(a) {
			break
		}
	}
	if sub.errs.Empty() {
		return
	}
	v.failed[a.name] = append(v.failed[a.name], r.name)
	for _, m := range sub.errs.All() {
		v.errs.Add(a.name, m)
	}
}

// message is FormatsMessages::getMessage.
func (v *Validator) message(a attribute, rule string) string {
	lower := ruleSnake(rule)
	if m, ok := v.inlineMessage(a.name, lower); ok {
		return m
	}
	if slices.Contains(sizeRules, rule) {
		return lang[lower+"."+v.attributeType(a)]
	}
	if m, ok := lang[lower]; ok {
		return m
	}
	return "validation." + lower
}

func (v *Validator) attributeType(a attribute) string {
	switch {
	case v.hasRule(a, numericRules...):
		return "numeric"
	case v.hasRule(a, "Array", "List"):
		return "array"
	}
	if val, _ := v.data.walkSegs(a.segs); val.Kind == KindFile {
		return "file"
	}
	return "string"
}

// inlineMessage is getFromLocalArray over the custom messages: the keys
// "name.rule", "rule" and "name", each against every custom key.
func (v *Validator) inlineMessage(name, lower string) (string, bool) {
	if len(v.msgs) == 0 {
		return "", false
	}
	source := sortedKeys(v.msgs)
	for _, key := range []string{name + "." + lower, lower, name} {
		for _, sk := range source {
			if strings.Contains(sk, "*") {
				if starMatch(sk, key) {
					return v.msgs[sk], true
				}
				continue
			}
			if sk == key {
				return v.msgs[sk], true
			}
		}
	}
	return "", false
}

// sortedKeys orders exact keys before patterns, each sorted.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		si, sj := strings.Contains(keys[i], "*"), strings.Contains(keys[j], "*")
		if si != sj {
			return !si
		}
		return keys[i] < keys[j]
	})
	return keys
}

// starMatch is preg_match('#^'.$pattern.'\z#u') with each "*" as ([^.]*).
func starMatch(pattern, s string) bool {
	if !utf8.ValidString(s) || !utf8.ValidString(pattern) {
		return false
	}
	parts := strings.Split(pattern, "*")
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	re, err := regexp.Compile(`^` + strings.Join(parts, `[^.]*`) + `$`)
	return err == nil && re.MatchString(s)
}

// displayable is getDisplayableAttribute: a custom name; else a wildcard
// expansion's own name; else the name in snake case with spaces.
func (v *Validator) displayable(a attribute) string {
	primary := a.name
	for pattern, keys := range v.implicit {
		if slices.Contains(keys, a.name) {
			primary = pattern
		}
	}
	names := []string{a.name}
	if primary != a.name {
		names = append(names, primary)
	}
	for _, n := range names {
		if m := customAttribute(v.attrs, n); m != "" {
			return m
		}
	}
	if primary != a.name {
		return a.name
	}
	return strings.ReplaceAll(snake(a.name), "_", " ")
}

func customAttribute(attrs map[string]string, name string) string {
	if m, ok := attrs[name]; ok {
		return m
	}
	for _, k := range sortedKeys(attrs) {
		if strings.Contains(k, "*") && starMatch(k, name) {
			return attrs[k]
		}
	}
	return ""
}

// makeReplacements is FormatsMessages::makeReplacements: the attribute
// placeholders are set aside while the rule's replacer runs, then filled.
func (v *Validator) makeReplacements(msg string, a attribute, rule string, params []string) string {
	disp := replacePositions(v.displayable(a), a.name)
	const t0, t1, t2 = "\x00\x01a\x00", "\x00\x01A\x00", "\x00\x01C\x00"
	msg = strings.NewReplacer(":attribute", t0, ":ATTRIBUTE", t1, ":Attribute", t2).Replace(msg)
	msg = replacePositions(msg, a.name)
	msg = v.replaceRule(msg, a, rule, params)
	return strings.NewReplacer(t0, disp, t1, strings.ToUpper(disp), t2, ucfirst(disp)).Replace(msg)
}

// replaceRule is the rule's replace* method in ReplacesAttributes.
func (v *Validator) replaceRule(msg string, a attribute, rule string, p []string) string {
	switch rule {
	case "Between":
		msg = strings.ReplaceAll(msg, ":min", p[0])
		return strings.ReplaceAll(msg, ":max", p[1])
	case "Max":
		return strings.ReplaceAll(msg, ":max", p[0])
	case "Min":
		return strings.ReplaceAll(msg, ":min", p[0])
	case "Size":
		return strings.ReplaceAll(msg, ":size", p[0])
	case "DateFormat":
		return strings.ReplaceAll(msg, ":format", p[0])
	case "In", "Mimetypes":
		return strings.ReplaceAll(msg, ":values", strings.Join(p, ", "))
	case "Before", "After", "BeforeOrEqual", "AfterOrEqual":
		if v.strtotime(p[0]) {
			return strings.ReplaceAll(msg, ":date", p[0])
		}
		return strings.ReplaceAll(msg, ":date", v.displayable(newAttribute(strings.Split(p[0], "."))))
	case "RequiredWith":
		names := make([]string, len(p))
		for i, f := range p {
			names[i] = v.displayable(newAttribute(strings.Split(f, ".")))
		}
		return strings.ReplaceAll(msg, ":values", strings.Join(names, " / "))
	}
	return msg
}

// strtotime reports whether strtotime() reads s (and gives a non-zero time).
func (v *Validator) strtotime(s string) bool {
	if _, ok := relativeDate(s, time.Unix(1, 0)); ok {
		return true
	}
	d, ok := parseDate(s)
	return ok && d.at.Unix() != 0
}

// replacePositions is replaceIndexPlaceholder, replacePositionPlaceholder
// and replaceOrdinalPositionPlaceholder (intl is loaded): ":index",
// ":position" and ":ordinal-position", and their ":first-" to ":tenth-"
// forms, become the numeric segments of the attribute name.
func replacePositions(msg, name string) string {
	for _, ph := range []struct {
		name string
		mod  func(int64) string
	}{
		{"index", func(n int64) string { return itoa(n) }},
		{"position", func(n int64) string { return itoa(n + 1) }},
		{"ordinal-position", func(n int64) string { return ordinal(n + 1) }},
	} {
		lower := strings.ToLower(msg)
		if !strings.Contains(lower, ":"+ph.name) && !strings.Contains(lower, "-"+ph.name) {
			continue
		}
		numeric := 1
		for _, seg := range strings.Split(name, ".") {
			if !isNumericString(seg) {
				continue
			}
			n := phpNumericToInt(seg)
			if numeric == 1 {
				msg = ireplace(msg, ":"+ph.name, ph.mod(n))
			}
			msg = ireplace(msg, ":"+positionWord(numeric)+"-"+ph.name, ph.mod(n))
			numeric++
		}
	}
	return msg
}

func positionWord(n int) string {
	words := []string{"", "first", "second", "third", "fourth", "fifth", "sixth", "seventh", "eighth", "ninth", "tenth"}
	if n < len(words) {
		return words[n]
	}
	return "other"
}

// ireplace is str_ireplace with ASCII case folding.
func ireplace(s, search, repl string) string {
	if search == "" {
		return s
	}
	ls, lsearch := strings.ToLower(s), strings.ToLower(search)
	if len(ls) != len(s) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(ls, lsearch)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		b.WriteString(repl)
		s, ls = s[i+len(search):], ls[i+len(search):]
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// ordinal is Number::ordinal in English.
func ordinal(n int64) string {
	suffix := "th"
	if m := n % 100; m < 11 || m > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return itoa(n) + suffix
}

// phpNumericToInt is (int) of a numeric string.
func phpNumericToInt(s string) int64 {
	n := parseNumber(strings.Trim(s, " \t\n\r\v\f"))
	if n.isInt {
		return n.i
	}
	if n.f >= 9.2e18 {
		return 1<<63 - 1
	}
	if n.f <= -9.2e18 {
		return -1 << 63
	}
	return int64(n.f)
}

func ucfirst(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	return strings.ToUpper(string(r)) + s[size:]
}

// ruleSnake is Str::snake of a rule name.
func ruleSnake(rule string) string { return snake(rule) }

// snake is Laravel's Str::snake($value).
func snake(s string) string {
	lower := s != ""
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			lower = false
			break
		}
	}
	if lower {
		return s
	}
	if !utf8.ValidString(s) {
		return ""
	}
	// ucwords: the first letter of the string and of every word after
	// " \t\r\n\f\v".
	b := []byte(s)
	for i := range b {
		if (i == 0 || strings.IndexByte(" \t\r\n\f\v", b[i-1]) >= 0) && b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 32
		}
	}
	// remove \s+ (UCP), then put "_" before each ASCII capital that follows
	// a character, and lowercase.
	var out []rune
	for _, r := range string(b) {
		if PCRESpace(r) {
			continue
		}
		if r >= 'A' && r <= 'Z' && len(out) > 0 {
			out = append(out, '_')
		}
		out = append(out, r)
	}
	return strings.ToLower(string(out))
}

// PCRESpace is PCRE's \s with PHP's /u.
func PCRESpace(r rune) bool {
	switch {
	case r >= 0x09 && r <= 0x0D, r == 0x20, r == 0x85, r == 0xA0, r == 0x1680, r == 0x180E,
		r >= 0x2000 && r <= 0x200A, r == 0x2028, r == 0x2029, r == 0x202F, r == 0x205F, r == 0x3000:
		return true
	}
	return false
}
