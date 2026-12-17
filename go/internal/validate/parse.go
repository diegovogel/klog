package validate

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Limits are PHP's max_input_vars and max_input_nesting_level.
type Limits struct {
	MaxFields int
	MaxDepth  int
}

// DefaultLimits are PHP's defaults, which production keeps (architecture 2.5).
var DefaultLimits = Limits{MaxFields: 1000, MaxDepth: 64}

// ErrTooManyFields reports that parsing stopped at max_input_vars, where PHP
// logs "Input variables exceeded 1000". The Input returned with it holds what
// PHP keeps.
var ErrTooManyFields = errors.New("validate: too many input fields")

// register is php_register_variable_ex (main/php_variables.c): it stores val
// in root under the bracketed name, as PHP fills $_GET, $_POST and
// parse_str()'s array.
func register(root *Input, name string, val Value, maxDepth int) {
	// The name is a C string.
	if i := strings.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimLeft(name, " ")
	b := []byte(name)

	// Spaces and dots in the top-level name become underscores, up to the
	// first '['.
	top := len(b)
	isArray := false
	for i, c := range b {
		if c == ' ' || c == '.' {
			b[i] = '_'
		} else if c == '[' {
			top, isArray = i, true
			break
		}
	}
	if top == 0 {
		return
	}
	topName := string(b[:top])
	if !isArray {
		root.Set(topName, val)
		return
	}

	table := root
	index, hasIndex := topName, true
	ip := top // at a '['
	for level := 1; ; level++ {
		if level > maxDepth {
			root.Delete(topName)
			return
		}
		ip++
		start := ip
		if ip < len(b) && b[ip] == ' ' {
			ip++
		}
		var key string
		appendKey := false
		if ip < len(b) && b[ip] == ']' {
			appendKey = true
		} else {
			end := strings.IndexByte(string(b[ip:]), ']')
			if end < 0 {
				// No closing bracket: the '[' is not an index. At the top
				// level the rest of the name joins the variable name, with
				// ' ', '.' and '[' as '_'.
				if index == topName && table == root {
					rest := []byte(string(b[start:]))
					for i, c := range rest {
						if c == ' ' || c == '.' || c == '[' {
							rest[i] = '_'
						}
					}
					root.Set(topName+"_"+string(rest), val)
					return
				}
				break
			}
			key = string(b[start : ip+end])
			ip += end
		}

		// Descend into (or create) the array at index.
		var child *Input
		if !hasIndex {
			c := Input{}
			if !table.appendNext(MapValue(c)) {
				return
			}
			v := table.entries[len(table.entries)-1].Value
			child = v.Map
		} else if v, ok := table.lookup(index); ok && v.Kind == KindMap {
			child = v.Map
		} else {
			table.Set(index, MapValue(Input{}))
			v, _ := table.lookup(index)
			child = v.Map
		}
		table = child
		index, hasIndex = key, !appendKey

		ip++
		if ip < len(b) && b[ip] == '[' {
			continue
		}
		break
	}
	if !hasIndex {
		table.appendNext(val)
		return
	}
	table.Set(index, val)
}

// urlDecode is php_url_decode: '+' is a space, %XX a byte, any other '%'
// stays.
func urlDecode(s string) string {
	if !strings.ContainsAny(s, "+%") {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '+':
			out = append(out, ' ')
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			out = append(out, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
		default:
			out = append(out, c)
		}
	}
	return string(out)
}

func isHex(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func unhex(c byte) byte {
	switch {
	case isDigit(c):
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// ParseQuery is PHP's parsing of a query string (php_default_treat_data,
// which parse_str() shares): empty segments between '&' are skipped, and a
// segment past max_input_vars stops parsing before it is stored.
func ParseQuery(raw string, l Limits) (Input, error) {
	var in Input
	count := 0
	for _, seg := range strings.Split(raw, "&") {
		if seg == "" {
			continue
		}
		count++
		if count > l.MaxFields {
			return in, ErrTooManyFields
		}
		name, value, _ := strings.Cut(seg, "=")
		register(&in, urlDecode(name), StringValue(urlDecode(value)), l.MaxDepth)
	}
	return in, nil
}

// ParseSymfonyQuery is Symfony's HeaderUtils::parseQuery, the parse of
// Request::normalizeQueryString (fullUrl, the session's previous URL). It
// keeps the top-level names ParseQuery mangles as parse_str does, so a.b
// and "a b" stay apart from a_b: each name up to its first '[' reaches
// parse_str hex-encoded, where no '.' or ' ' is left to mangle, and is
// decoded after. A first '[' that parse_str turned into '_' (no closing
// bracket) is restored; what follows it is mangled as parse_str mangles it.
func ParseSymfonyQuery(raw string, l Limits) (Input, error) {
	segs := strings.Split(raw, "&")
	for i, v := range segs {
		if j := strings.IndexByte(v, 0); j >= 0 {
			v = v[:j]
		}
		k, rest := v, ""
		if j := strings.IndexByte(v, '='); j >= 0 {
			k, rest = v[:j], v[j:]
		}
		k = urlDecode(k)
		if j := strings.IndexByte(k, 0); j >= 0 {
			k = k[:j]
		}
		k = strings.TrimLeft(k, " ")
		top, brackets := k, ""
		if j := strings.IndexByte(k, '['); j >= 0 {
			top, brackets = k[:j], k[j:]
		}
		// Symfony rawurlencodes the brackets part; any escape that
		// parse_str decodes back to the same bytes will do.
		var b strings.Builder
		b.WriteString(hex.EncodeToString([]byte(top)))
		for _, c := range []byte(brackets) {
			fmt.Fprintf(&b, "%%%02X", c)
		}
		b.WriteString(rest)
		segs[i] = b.String()
	}
	parsed, err := ParseQuery(strings.Join(segs, "&"), l)
	var in Input
	for _, e := range parsed.Entries() {
		name, after, restored := strings.Cut(e.Key, "_")
		top, _ := hex.DecodeString(name)
		key := string(top)
		if restored {
			key += "[" + after
		}
		in.Set(key, e.Value)
	}
	return in, err
}

// ParseForm is PHP's reading of an application/x-www-form-urlencoded body
// (add_post_var in main/php_variables.c), which differs from ParseQuery: an
// empty segment counts as a field, and the field past max_input_vars is
// stored before parsing stops, so PHP keeps 1,001.
func ParseForm(body []byte, l Limits) (Input, error) {
	var in Input
	s := string(body)
	count := 0
	for pos := 0; pos < len(s); {
		end := strings.IndexByte(s[pos:], '&')
		seg := s[pos:]
		next := len(s)
		if end >= 0 {
			seg = s[pos : pos+end]
			next = pos + end + 1
		}
		name, value, _ := strings.Cut(seg, "=")
		register(&in, urlDecode(name), StringValue(urlDecode(value)), l.MaxDepth)
		pos = next
		count++
		if count > l.MaxFields {
			return in, ErrTooManyFields
		}
	}
	return in, nil
}

// jsonMaxDepth is json_decode's default depth: a value nested in 512
// arrays or objects is refused.
const jsonMaxDepth = 512

// ParseJSON is Laravel's json(): (array) json_decode($body ?: '[]', true).
// What json_decode refuses (a syntax error, trailing data, invalid UTF-8, a
// lone surrogate escape, nesting past its depth) is empty input; a top-level
// scalar becomes the array [0 => value], as PHP's (array) cast does, and null
// an empty one. Numbers keep their text.
func ParseJSON(body []byte) Input {
	in, _, _ := ParseJSONLimit(body, math.MaxInt)
	return in
}

// JSONValuesAtMost bounds the values ParseJSONLimit counts for body: a
// value starts only at the top level and after a '[', ',' or ':' byte.
// Counting those bytes inside strings too only over-counts.
func JSONValuesAtMost(body []byte) int {
	n := 1
	for _, c := range body {
		if c == '[' || c == ',' || c == ':' {
			n++
		}
	}
	return n
}

// ParseJSONLimit is ParseJSON that stops once the body holds more than
// maxValues values (every scalar, array and object counts one): ok is
// false then, whether or not the rest would decode, and in is empty.
// values is how many the body held, the measure of what its parsed input
// costs in memory.
func ParseJSONLimit(body []byte, maxValues int) (in Input, values int, ok bool) {
	s := string(body)
	if s == "" || s == "0" {
		return Input{}, 0, true
	}
	if !utf8.ValidString(s) {
		return Input{}, 0, true
	}
	p := jsonParser{s: s, max: maxValues}
	p.skipSpace()
	v, ok := p.value(0)
	if p.over {
		return Input{}, p.values, false
	}
	if !ok {
		return Input{}, p.values, true
	}
	p.skipSpace()
	if p.i != len(p.s) {
		return Input{}, p.values, true
	}
	switch v.Kind {
	case KindMap:
		return *v.Map, p.values, true
	case KindNull:
		return Input{}, p.values, true
	}
	in.Set("0", v)
	return in, p.values, true
}

type jsonParser struct {
	s      string
	i      int
	values int  // values met so far
	max    int  // the most values allowed
	over   bool // more than max were met
}

func (p *jsonParser) skipSpace() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *jsonParser) value(depth int) (Value, bool) {
	if p.i >= len(p.s) {
		return Value{}, false
	}
	if p.values++; p.values > p.max {
		p.over = true
		return Value{}, false
	}
	switch c := p.s[p.i]; {
	case c == '{':
		if depth+1 >= jsonMaxDepth {
			return Value{}, false
		}
		p.i++
		var m Input
		p.skipSpace()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			return MapValue(m), true
		}
		for {
			p.skipSpace()
			key, ok := p.str()
			if !ok {
				return Value{}, false
			}
			p.skipSpace()
			if p.i >= len(p.s) || p.s[p.i] != ':' {
				return Value{}, false
			}
			p.i++
			p.skipSpace()
			v, ok := p.value(depth + 1)
			if !ok {
				return Value{}, false
			}
			m.Set(key, v)
			p.skipSpace()
			if p.i >= len(p.s) {
				return Value{}, false
			}
			if p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.s[p.i] == '}' {
				p.i++
				return MapValue(m), true
			}
			return Value{}, false
		}
	case c == '[':
		if depth+1 >= jsonMaxDepth {
			return Value{}, false
		}
		p.i++
		var m Input
		p.skipSpace()
		if p.i < len(p.s) && p.s[p.i] == ']' {
			p.i++
			return MapValue(m), true
		}
		for {
			p.skipSpace()
			v, ok := p.value(depth + 1)
			if !ok {
				return Value{}, false
			}
			m.appendNext(v)
			p.skipSpace()
			if p.i >= len(p.s) {
				return Value{}, false
			}
			if p.s[p.i] == ',' {
				p.i++
				continue
			}
			if p.s[p.i] == ']' {
				p.i++
				return MapValue(m), true
			}
			return Value{}, false
		}
	case c == '"':
		s, ok := p.str()
		return StringValue(s), ok
	case c == 't':
		return Value{Kind: KindBool, Bool: true}, p.word("true")
	case c == 'f':
		return Value{Kind: KindBool}, p.word("false")
	case c == 'n':
		return Value{}, p.word("null")
	case c == '-' || isDigit(c):
		return p.number()
	}
	return Value{}, false
}

func (p *jsonParser) word(w string) bool {
	if strings.HasPrefix(p.s[p.i:], w) {
		p.i += len(w)
		return true
	}
	return false
}

func (p *jsonParser) number() (Value, bool) {
	start := p.i
	if p.s[p.i] == '-' {
		p.i++
	}
	switch {
	case p.i < len(p.s) && p.s[p.i] == '0':
		p.i++
	case p.i < len(p.s) && p.s[p.i] >= '1' && p.s[p.i] <= '9':
		for p.i < len(p.s) && isDigit(p.s[p.i]) {
			p.i++
		}
	default:
		return Value{}, false
	}
	if p.i < len(p.s) && p.s[p.i] == '.' {
		p.i++
		n := 0
		for p.i < len(p.s) && isDigit(p.s[p.i]) {
			p.i++
			n++
		}
		if n == 0 {
			return Value{}, false
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		n := 0
		for p.i < len(p.s) && isDigit(p.s[p.i]) {
			p.i++
			n++
		}
		if n == 0 {
			return Value{}, false
		}
	}
	return Value{Kind: KindNumber, Str: p.s[start:p.i]}, true
}

// str reads a JSON string. PHP refuses control characters and a lone
// surrogate escape.
func (p *jsonParser) str() (string, bool) {
	if p.i >= len(p.s) || p.s[p.i] != '"' {
		return "", false
	}
	p.i++
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return b.String(), true
		case c < 0x20:
			return "", false
		case c != '\\':
			b.WriteByte(c)
			p.i++
			continue
		}
		p.i++
		if p.i >= len(p.s) {
			return "", false
		}
		e := p.s[p.i]
		p.i++
		switch e {
		case '"', '\\', '/':
			b.WriteByte(e)
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, ok := p.hex4()
			if !ok {
				return "", false
			}
			if utf16.IsSurrogate(r) {
				if r >= 0xDC00 || !strings.HasPrefix(p.s[p.i:], `\u`) {
					return "", false
				}
				p.i += 2
				r2, ok := p.hex4()
				if !ok || r2 < 0xDC00 || r2 > 0xDFFF {
					return "", false
				}
				r = utf16.DecodeRune(r, r2)
			}
			b.WriteRune(r)
		default:
			return "", false
		}
	}
	return "", false
}

func (p *jsonParser) hex4() (rune, bool) {
	if p.i+4 > len(p.s) {
		return 0, false
	}
	var r rune
	for k := 0; k < 4; k++ {
		c := p.s[p.i+k]
		if !isHex(c) {
			return 0, false
		}
		r = r<<4 | rune(unhex(c))
	}
	p.i += 4
	return r, true
}

// Builder assembles a multipart body's input as PHP's rfc1867 handler and
// Laravel do: text parts into the fields array, file parts into a separate
// files array (Symfony's FileBag), each under the bracket rules, merged when
// read. Only text parts count toward max_input_vars; the caller limits file
// parts (max_file_uploads) and parts in all (max_multipart_body_parts).
type Builder struct {
	limits Limits
	fields Input
	files  Input
	count  int
}

// NewBuilder starts an empty multipart input.
func NewBuilder(l Limits) *Builder { return &Builder{limits: l} }

// AddField stores a text part. Past max_input_vars it stores nothing and
// returns ErrTooManyFields; PHP keeps reading the body's file parts.
func (b *Builder) AddField(name, value string) error {
	b.count++
	if b.count > b.limits.MaxFields {
		return ErrTooManyFields
	}
	register(&b.fields, name, StringValue(value), b.limits.MaxDepth)
	return nil
}

// AddFile stores a file part, with ClientName as the part's filename
// parameter and ClientType its Content-Type. A part with an empty file name
// is PHP's UPLOAD_ERR_NO_FILE, which leaves no file (Symfony's FileBag makes
// it null and Laravel's filterFiles drops it). As Symfony's UploadedFile
// does, the client name keeps only what follows the last '/' or '\', and a
// missing client type is application/octet-stream.
func (b *Builder) AddFile(name string, f *UploadedFile) error {
	v := Value{}
	if f != nil && f.ClientName != "" {
		c := *f
		if i := strings.LastIndexAny(c.ClientName, "/\\"); i >= 0 {
			c.ClientName = c.ClientName[i+1:]
		}
		if c.ClientType == "" {
			c.ClientType = "application/octet-stream"
		}
		v = Value{Kind: KindFile, File: &c}
	}
	register(&b.files, name, v, b.limits.MaxDepth)
	return nil
}

// Fields are the text parts, uncleaned: Laravel's request bag.
func (b *Builder) Fields() Input { return b.fields.Clone() }

// Files are the file parts as Laravel's allFiles() holds them: without the
// parts that had no file, nor arrays left empty by that (filterFiles in
// Illuminate\Http\Request).
func (b *Builder) Files() Input { return filterFiles(b.files) }

func filterFiles(in Input) Input {
	out := Input{next: in.next, hasNext: in.hasNext}
	for _, e := range in.entries {
		v := e.Value
		if v.Kind == KindMap {
			v = MapValue(filterFiles(*v.Map))
		}
		if blankFile(v) {
			continue
		}
		out.Set(e.Key, v)
	}
	// Set moved the next free index; PHP's unset keeps the array's own.
	out.next, out.hasNext = in.next, in.hasNext
	return out
}

func blankFile(v Value) bool {
	return v.Kind == KindNull || (v.Kind == KindMap && v.Map.Len() == 0)
}

// MergeFiles is Laravel's mergeFilesWithInput (InteractsWithInput.php), how
// all() adds allFiles() to input(): a file takes a key the input lacks or
// holds blank (null, an empty or whitespace string, an empty array), two
// arrays merge recursively, and any other input value wins. input is the
// cleaned body with the query merged under it (MergeUnder).
func MergeFiles(input, files Input) Input {
	out := input.Clone()
	for _, e := range files.entries {
		cur, ok := out.lookup(e.Key)
		switch {
		case !ok || cur.Kind == KindNull:
			out.Set(e.Key, e.Value.clone())
		case Blank(cur):
			out.Set(e.Key, e.Value.clone())
		case cur.Kind == KindMap && e.Value.Kind == KindMap:
			m := MergeFiles(*cur.Map, *e.Value.Map)
			out.Set(e.Key, MapValue(m))
		}
	}
	return out
}

// Blank is Laravel's blank() for an input value: null, a string PHP's
// trim() leaves empty, or an empty array.
func Blank(v Value) bool {
	switch v.Kind {
	case KindNull:
		return true
	case KindString:
		return phpTrim(v.Str) == ""
	case KindMap:
		return v.Map == nil || v.Map.Len() == 0
	}
	return false
}
