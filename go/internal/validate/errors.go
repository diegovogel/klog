package validate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Errors is Laravel's MessageBag: messages per key, keys in the order their
// first message was added. The zero value is empty.
type Errors struct {
	keys     []string
	messages map[string][]string
}

// Add appends message under key, unless key already holds that exact
// message (MessageBag::isUnique).
func (e *Errors) Add(key, message string) {
	if e.messages == nil {
		e.messages = map[string][]string{}
	}
	list, ok := e.messages[key]
	if !ok {
		e.keys = append(e.keys, key)
	}
	for _, m := range list {
		if m == message {
			return
		}
	}
	e.messages[key] = append(list, message)
}

// Has reports whether key holds a message.
func (e Errors) Has(key string) bool { return len(e.messages[key]) > 0 }

// First is MessageBag::first: the first message under key, or, when key
// is no key of the bag and holds a "*", the first message of the first key
// it matches (Str::is), keys in the order they were added; else "".
func (e Errors) First(key string) string {
	if list := e.messages[key]; len(list) > 0 {
		return list[0]
	}
	if strings.Contains(key, "*") {
		for _, k := range e.keys {
			if list := e.messages[k]; len(list) > 0 && strIs(key, k) {
				return list[0]
			}
		}
	}
	return ""
}

// strIs is Str::is for one pattern: value matches when each "*" of the
// pattern stands for any run of bytes, newlines included. Its regex has
// the /u flag, so a value that is not valid UTF-8 matches no wildcard.
func strIs(pattern, value string) bool {
	if pattern == "*" || pattern == value {
		return true
	}
	if !utf8.ValidString(value) {
		return false
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return false
	}
	if !strings.HasPrefix(value, parts[0]) {
		return false
	}
	value = value[len(parts[0]):]
	last := parts[len(parts)-1]
	for _, p := range parts[1 : len(parts)-1] {
		i := strings.Index(value, p)
		if i < 0 {
			return false
		}
		value = value[i+len(p):]
	}
	return len(value) >= len(last) && strings.HasSuffix(value, last)
}

// Get lists the messages under key.
func (e Errors) Get(key string) []string { return append([]string(nil), e.messages[key]...) }

// Keys lists the keys in order.
func (e Errors) Keys() []string { return append([]string(nil), e.keys...) }

// All lists every message, key by key (MessageBag::all).
func (e Errors) All() []string {
	var all []string
	for _, k := range e.keys {
		all = append(all, e.messages[k]...)
	}
	return all
}

// Empty reports whether there are no messages.
func (e Errors) Empty() bool { return len(e.keys) == 0 }

// MarshalJSON writes {"key": ["message", ...], ...} in key order, the shape
// of Laravel's 422 JSON "errors" object. It leaves <, > and & alone, but
// json.Marshal escapes them again; Laravel's json_encode escapes neither
// them nor anything but "/" and non-ASCII, which the caller writing a 422
// answer must match.
func (e Errors) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range e.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		if err := writeJSON(&b, k); err != nil {
			return nil, err
		}
		b.WriteByte(':')
		if err := writeJSON(&b, e.messages[k]); err != nil {
			return nil, err
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func writeJSON(b *bytes.Buffer, v any) error {
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	b.Truncate(b.Len() - 1)
	return nil
}

// UnmarshalJSON reads the MarshalJSON form, keeping the key order. It also
// reads null (no errors) and the goldens' pair form, [[key, [message, ...]],
// ...].
func (e *Errors) UnmarshalJSON(data []byte) error {
	*e = Errors{}
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("null")) {
		return nil
	}
	if len(data) > 0 && data[0] == '[' {
		var raw [][2]json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil {
			return err
		}
		for _, p := range raw {
			var key string
			var list []string
			if err := json.Unmarshal(p[0], &key); err != nil {
				return err
			}
			if err := json.Unmarshal(p[1], &list); err != nil {
				return err
			}
			for _, m := range list {
				e.Add(key, m)
			}
		}
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return errors.New("validate: errors are not an object")
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := tok.(string)
		if !ok {
			return fmt.Errorf("validate: errors key %v", tok)
		}
		var list []string
		if err := dec.Decode(&list); err != nil {
			return err
		}
		for _, m := range list {
			e.Add(key, m)
		}
		if len(list) == 0 {
			if e.messages == nil {
				e.messages = map[string][]string{}
			}
			if _, ok := e.messages[key]; !ok {
				e.keys = append(e.keys, key)
				e.messages[key] = nil
			}
		}
	}
	_, err = dec.Token()
	return err
}

// Summary is ValidationException::summarize: the first message, then
// " (and N more error)" or "errors)" for the rest; "The given data was
// invalid." when there is none. It is the "message" of a 422 JSON answer.
func Summary(e Errors) string {
	all := e.All()
	if len(all) == 0 {
		return "The given data was invalid."
	}
	msg := all[0]
	switch n := len(all) - 1; {
	case n == 1:
		msg += " (and 1 more error)"
	case n > 1:
		msg += fmt.Sprintf(" (and %d more errors)", n)
	}
	return msg
}
