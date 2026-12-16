// Package validate holds request input as PHP sees it, Laravel's input
// cleaning, and Laravel's validation rules and English messages.
//
// Input is a PHP array: ordered entries with string keys. A key PHP would
// store as an integer is kept as its decimal string, as PHP prints it, and
// still counts as an integer for PHP's next free index (a later "a[]").
package validate

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// Kind is the PHP type of a Value.
type Kind uint8

// The kinds are named Kind... because String and File are also rules.
const (
	KindNull Kind = iota
	KindString
	KindBool
	KindNumber // a JSON number; Str holds its literal text
	KindMap    // a PHP array
	KindFile   // an uploaded file part
)

// Input is a PHP array. The zero value is an empty array.
type Input struct {
	entries []Entry
	index   map[string]int
	// next is PHP's nNextFreeElement: the key "a[]" appends at. hasNext is
	// false until an integer key was stored (PHP's ZEND_LONG_MIN), when the
	// next append is at 0.
	next    int64
	hasNext bool
}

// Entry is one key and its value.
type Entry struct {
	Key   string
	Value Value
}

// Value is one PHP value.
type Value struct {
	Kind Kind
	Str  string        // String; also the literal text of a Number
	Bool bool          // Bool (JSON only)
	Map  *Input        // Map
	File *UploadedFile // File
}

// UploadedFile is one file part of a multipart body.
type UploadedFile struct {
	Field      string // the part's form name
	ClientName string
	ClientType string
	Size       int64
	Head       []byte // up to the first 512 bytes, for type sniffing
	SpoolName  string // name under the data root's tmp/ folder; "" if not spooled
	Err        error  // a part over the size limit and so on: Laravel's isValid() is false
	// Type is the type sniffed from the contents (Symfony's getMimeType,
	// finfo in PHP). The caller sets it before validation; the mimetypes
	// rule reads it.
	Type string
}

// StringValue is a String Value.
func StringValue(s string) Value { return Value{Kind: KindString, Str: s} }

// MapValue is a Map Value holding in.
func MapValue(in Input) Value { return Value{Kind: KindMap, Map: &in} }

// Len is the number of entries.
func (in *Input) Len() int { return len(in.entries) }

// Keys lists the keys in order.
func (in *Input) Keys() []string {
	keys := make([]string, len(in.entries))
	for i, e := range in.entries {
		keys[i] = e.Key
	}
	return keys
}

// Entries lists the entries in order. The slice is a copy; nested maps are
// shared.
func (in *Input) Entries() []Entry {
	return append([]Entry(nil), in.entries...)
}

func (in *Input) lookup(key string) (Value, bool) {
	if in == nil {
		return Value{}, false
	}
	i, ok := in.index[key]
	if !ok {
		return Value{}, false
	}
	return in.entries[i].Value, true
}

// walk follows a dot path through nested maps, as data_get does.
func (in *Input) walk(path string) (Value, bool) {
	cur := in
	segs := strings.Split(path, ".")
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

// Get is Laravel's Arr::get: the top-level key named path when there is one,
// else the value at the dot path "a.b.0".
func (in *Input) Get(path string) (Value, bool) {
	if v, ok := in.lookup(path); ok {
		return v, true
	}
	return in.walk(path)
}

// String is the value at path when it is a String, or the text of a Number.
func (in *Input) String(path string) (string, bool) {
	v, ok := in.Get(path)
	if !ok || (v.Kind != KindString && v.Kind != KindNumber) {
		return "", false
	}
	return v.Str, true
}

// Has is Laravel's has() (Arr::has): the path is present, even when null.
func (in *Input) Has(path string) bool {
	_, ok := in.Get(path)
	return ok
}

// Filled is Laravel's filled(): the value at the dot path (data_get) is a
// bool, an array, or something whose string form PHP's trim() leaves
// non-empty. A missing path is not filled.
func (in *Input) Filled(path string) bool {
	v, ok := in.walk(path)
	if !ok {
		return false
	}
	switch v.Kind {
	case KindBool, KindMap, KindFile:
		return true
	case KindNull:
		return false
	}
	return phpTrim(v.Str) != ""
}

// Set stores v under key: in place when the key exists, else appended.
func (in *Input) Set(key string, v Value) {
	if i, ok := in.index[key]; ok {
		in.entries[i].Value = v
		return
	}
	if in.index == nil {
		in.index = map[string]int{}
	}
	in.index[key] = len(in.entries)
	in.entries = append(in.entries, Entry{Key: key, Value: v})
	if n, ok := phpIntKey(key); ok && (!in.hasNext || n >= in.next) {
		if n < math.MaxInt64 {
			in.next = n + 1
		} else {
			in.next = math.MaxInt64
		}
		in.hasNext = true
	}
}

// appendNext is PHP's next_index_insert: it stores v under the next free
// integer key, or reports false when there is none (the key would pass
// PHP_INT_MAX).
func (in *Input) appendNext(v Value) bool {
	n := int64(0)
	if in.hasNext {
		n = in.next
	}
	if in.hasNext && n == math.MaxInt64 {
		return false
	}
	in.Set(fmt.Sprint(n), v)
	return true
}

// Delete removes key. Like PHP's unset, it leaves the next free index alone.
func (in *Input) Delete(key string) {
	i, ok := in.index[key]
	if !ok {
		return
	}
	in.entries = append(in.entries[:i:i], in.entries[i+1:]...)
	delete(in.index, key)
	for j := i; j < len(in.entries); j++ {
		in.index[in.entries[j].Key] = j
	}
}

// Clone is a deep copy.
func (in *Input) Clone() Input {
	out := Input{next: in.next, hasNext: in.hasNext}
	if len(in.entries) == 0 {
		return out
	}
	out.entries = make([]Entry, len(in.entries))
	out.index = make(map[string]int, len(in.entries))
	for i, e := range in.entries {
		out.entries[i] = Entry{Key: e.Key, Value: e.Value.clone()}
		out.index[e.Key] = i
	}
	return out
}

func (v Value) clone() Value {
	switch v.Kind {
	case KindMap:
		if v.Map != nil {
			c := v.Map.Clone()
			v.Map = &c
		}
	case KindFile:
		if v.File != nil {
			f := *v.File
			f.Head = append([]byte(nil), f.Head...)
			v.File = &f
		}
	}
	return v
}

// MergeUnder is PHP's `in + base`, Laravel's input(): every entry of in,
// then the entries of base whose key in lacks. Not recursive: a key in
// both keeps in's whole value.
func (in *Input) MergeUnder(base Input) Input {
	out := in.Clone()
	for _, e := range base.entries {
		if _, ok := out.index[e.Key]; !ok {
			out.Set(e.Key, e.Value.clone())
		}
	}
	return out
}

// Except is Laravel's Arr::except: each key is removed at the top level when
// it is a top-level key, else at its dot path.
func (in *Input) Except(keys ...string) Input {
	out := in.Clone()
	for _, key := range keys {
		if _, ok := out.index[key]; ok {
			out.Delete(key)
			continue
		}
		segs := strings.Split(key, ".")
		cur := &out
		for len(segs) > 1 {
			v, ok := cur.lookup(segs[0])
			if !ok || v.Kind != KindMap {
				cur = nil
				break
			}
			cur = v.Map
			segs = segs[1:]
		}
		if cur != nil {
			cur.Delete(segs[0])
		}
	}
	return out
}

// WithoutFiles drops every File value, at any depth, as RedirectResponse's
// removeFilesFromInput does before input is flashed.
func (in *Input) WithoutFiles() Input {
	out := Input{next: in.next, hasNext: in.hasNext}
	for _, e := range in.entries {
		switch e.Value.Kind {
		case KindFile:
			continue
		case KindMap:
			m := e.Value.Map.WithoutFiles()
			out.Set(e.Key, MapValue(m))
		default:
			out.Set(e.Key, e.Value)
		}
	}
	return out
}

// The JSON form, for session data and goldens: an array of [key, value]
// pairs. A value is null, a string, true or false, {"number": text}, a
// nested pair array, or {"file": {...}}. A string or key that is not valid
// UTF-8 is {"b64": base64}, so bytes survive the round trip.

// MarshalJSON writes the pair form.
func (in Input) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	in.encode(&b)
	return b.Bytes(), nil
}

func (in *Input) encode(b *bytes.Buffer) {
	b.WriteByte('[')
	for i, e := range in.entries {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('[')
		encodeString(b, e.Key)
		b.WriteByte(',')
		e.Value.encode(b)
		b.WriteByte(']')
	}
	b.WriteByte(']')
}

func (v Value) encode(b *bytes.Buffer) {
	switch v.Kind {
	case KindString:
		encodeString(b, v.Str)
	case KindBool:
		if v.Bool {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case KindNumber:
		b.WriteString(`{"number":`)
		encodeString(b, v.Str)
		b.WriteByte('}')
	case KindMap:
		if v.Map == nil {
			b.WriteString("[]")
			return
		}
		v.Map.encode(b)
	case KindFile:
		f := v.File
		if f == nil {
			f = &UploadedFile{}
		}
		j := fileJSON{Field: f.Field, ClientName: f.ClientName, ClientType: f.ClientType, Size: f.Size,
			Head: f.Head, SpoolName: f.SpoolName, Type: f.Type}
		if f.Err != nil {
			j.Error, _ = json.Marshal(f.Err.Error())
		}
		raw, _ := json.Marshal(j)
		b.WriteString(`{"file":`)
		b.Write(raw)
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

type fileJSON struct {
	Field      string `json:"field"`
	ClientName string `json:"client_name"`
	ClientType string `json:"client_type"`
	Size       int64  `json:"size"`
	Head       []byte `json:"head,omitempty"`
	SpoolName  string `json:"spool_name,omitempty"`
	Type       string `json:"type,omitempty"`
	// Error is the message of UploadedFile.Err; a golden writes PHP's
	// UPLOAD_ERR_* number instead, 0 for none.
	Error json.RawMessage `json:"error,omitempty"`
}

func encodeString(b *bytes.Buffer, s string) {
	if !utf8.ValidString(s) {
		b.WriteString(`{"b64":"`)
		b.WriteString(base64.StdEncoding.EncodeToString([]byte(s)))
		b.WriteString(`"}`)
		return
	}
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	b.Truncate(b.Len() - 1) // the encoder's newline
}

// UnmarshalJSON reads the pair form.
func (in *Input) UnmarshalJSON(data []byte) error {
	var pairs []json.RawMessage
	if err := json.Unmarshal(data, &pairs); err != nil {
		return err
	}
	*in = Input{}
	for _, p := range pairs {
		var kv []json.RawMessage
		if err := json.Unmarshal(p, &kv); err != nil {
			return err
		}
		if len(kv) != 2 {
			return fmt.Errorf("validate: input pair with %d elements", len(kv))
		}
		key, err := decodeString(kv[0])
		if err != nil {
			return err
		}
		v, err := decodeValue(kv[1])
		if err != nil {
			return err
		}
		in.Set(key, v)
	}
	return nil
}

func decodeString(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		err := json.Unmarshal(raw, &s)
		return s, err
	}
	var o struct {
		B64 *string `json:"b64"`
	}
	if err := json.Unmarshal(raw, &o); err != nil || o.B64 == nil {
		return "", fmt.Errorf("validate: not a string: %s", raw)
	}
	b, err := base64.StdEncoding.DecodeString(*o.B64)
	return string(b), err
}

func decodeValue(raw json.RawMessage) (Value, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return Value{}, errors.New("validate: empty value")
	}
	switch raw[0] {
	case 'n':
		return Value{}, nil
	case 't', 'f':
		var b bool
		err := json.Unmarshal(raw, &b)
		return Value{Kind: KindBool, Bool: b}, err
	case '"':
		s, err := decodeString(raw)
		return StringValue(s), err
	case '[':
		var m Input
		err := m.UnmarshalJSON(raw)
		return MapValue(m), err
	case '{':
		var o map[string]json.RawMessage
		if err := json.Unmarshal(raw, &o); err != nil {
			return Value{}, err
		}
		switch {
		case o["b64"] != nil:
			s, err := decodeString(raw)
			return StringValue(s), err
		case o["number"] != nil:
			s, err := decodeString(o["number"])
			return Value{Kind: KindNumber, Str: s}, err
		case o["file"] != nil:
			var j fileJSON
			if err := json.Unmarshal(o["file"], &j); err != nil {
				return Value{}, err
			}
			f := &UploadedFile{Field: j.Field, ClientName: j.ClientName, ClientType: j.ClientType, Size: j.Size,
				Head: j.Head, SpoolName: j.SpoolName, Type: j.Type}
			if err := decodeFileError(f, j.Error); err != nil {
				return Value{}, err
			}
			return Value{Kind: KindFile, File: f}, nil
		}
	}
	return Value{}, fmt.Errorf("validate: unknown input value %s", raw)
}

func decodeFileError(f *UploadedFile, raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if raw[0] == '"' {
		var msg string
		if err := json.Unmarshal(raw, &msg); err != nil {
			return err
		}
		if msg != "" {
			f.Err = errors.New(msg)
		}
		return nil
	}
	var code int
	if err := json.Unmarshal(raw, &code); err != nil {
		return err
	}
	if code != 0 {
		f.Err = fmt.Errorf("upload error %d", code)
	}
	return nil
}
