// Package secret holds the app's secrets and the code that uses them: the
// redacting Value type, the k1: box that seals columns at rest, HMAC
// helpers, and random tokens, digits and UUIDs drawn from an injected reader
// (architecture sections 1, 5.1 and 7).
package secret

import (
	"fmt"
	"log/slog"
)

// Redacted is what every printed form of a Value shows.
const Redacted = "[redacted]"

// Value is a secret string. Every way of printing it (fmt verbs, slog,
// JSON, text) shows Redacted; only Reveal returns the value, and archtest
// allows Reveal in this package, mail and app only.
//
// The string sits behind a pointer: fmt cannot call methods on a Value held
// in an unexported struct field, and prints its fields instead, which then
// show only an address.
type Value struct{ p *string }

// New wraps s.
func New(s string) Value { return Value{p: &s} }

// Reveal returns the secret.
func (v Value) Reveal() string {
	if v.p == nil {
		return ""
	}
	return *v.p
}

// IsZero reports whether the value is empty.
func (v Value) IsZero() bool { return v.Reveal() == "" }

func (Value) String() string   { return Redacted }
func (Value) GoString() string { return Redacted }

// Format covers every fmt verb, including %d and %x, which would otherwise
// print the struct's field.
func (Value) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(Redacted)) }

func (Value) LogValue() slog.Value         { return slog.StringValue(Redacted) }
func (Value) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }
func (Value) MarshalText() ([]byte, error) { return []byte(Redacted), nil }
