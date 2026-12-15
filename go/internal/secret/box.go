package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// KeySize is the length of KLOG_SECRET and of every derived subkey.
const KeySize = 32

// HKDF labels of the subkeys (architecture 5.1). A label names its use and
// its version, so a new format gets a new label and never reuses a key.
const (
	LabelColumns   = "klog/columns/v1"
	LabelSession   = "klog/session/v1"
	LabelRemember  = "klog/remember/v1"
	LabelEmailCode = "klog/email-code/v1"
)

// ErrKey is returned for a secret that is not base64 of exactly 32 bytes.
var ErrKey = errors.New("secret: want standard base64 of exactly 32 bytes")

// Key is a decoded app secret (KLOG_SECRET or one of KLOG_PREVIOUS_SECRETS).
// Like Value, it prints only Redacted, and its bytes sit behind a pointer so
// that a Key in an unexported struct field prints as an address.
type Key struct{ raw *[KeySize]byte }

func (Key) String() string               { return Redacted }
func (Key) GoString() string             { return Redacted }
func (Key) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(Redacted)) }
func (Key) LogValue() slog.Value         { return slog.StringValue(Redacted) }
func (Key) MarshalJSON() ([]byte, error) { return []byte(`"` + Redacted + `"`), nil }
func (Key) MarshalText() ([]byte, error) { return []byte(Redacted), nil }

// ParseKey decodes a KLOG_SECRET value: standard, padded base64 of exactly
// 32 bytes.
func ParseKey(v Value) (Key, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(v.Reveal())
	if err != nil || len(raw) != KeySize {
		return Key{}, ErrKey
	}
	return Key{raw: (*[KeySize]byte)(raw)}, nil
}

// Subkey derives the 32-byte key for one use with HKDF-SHA256 (no salt, the
// label as info).
func (k Key) Subkey(label string) []byte {
	if k.raw == nil {
		panic("secret: Subkey of a zero Key")
	}
	key, err := hkdf.Key(sha256.New, k.raw[:], nil, label, KeySize)
	if err != nil {
		// Only an output length above 255*32 bytes can fail.
		panic(err)
	}
	return key
}

// The k1 format of a sealed column (laravel-compat spike, secretbox):
//
//	stored = "k1:" + base64url_nopad( nonce(12) || ciphertext || tag(16) )
//
// AES-256-GCM under the LabelColumns subkey, with the caller's context string
// (for example "users.two_factor_secret:42") as additional data, so a value
// copied to another row or column does not open. The prefix is the version.
const prefixK1 = "k1:"

var (
	// ErrFormat is a stored value that is not in a known format.
	ErrFormat = errors.New("secret: unknown or malformed sealed value")
	// ErrOpen is a sealed value that no key opens for that context.
	ErrOpen = errors.New("secret: sealed value does not authenticate")
)

// Box seals with the current key and opens with the current key or any
// previous one (KLOG_PREVIOUS_SECRETS), so the secret can be rotated
// without re-sealing every row.
type Box struct {
	aeads []cipher.AEAD
	rand  io.Reader
}

// NewBox builds a box. Nonces are read from rand (the app's random source).
func NewBox(rand io.Reader, current Key, previous ...Key) (*Box, error) {
	if rand == nil {
		return nil, errors.New("secret: NewBox needs a random source")
	}
	b := &Box{rand: rand}
	for _, k := range append([]Key{current}, previous...) {
		if k.raw == nil {
			return nil, ErrKey
		}
		block, err := aes.NewCipher(k.Subkey(LabelColumns))
		if err != nil {
			return nil, err
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		b.aeads = append(b.aeads, aead)
	}
	return b, nil
}

// Seal encrypts plaintext for one context with the current key.
func (b *Box) Seal(plaintext []byte, context string) (string, error) {
	aead := b.aeads[0]
	nonce := make([]byte, aead.NonceSize(), aead.NonceSize()+len(plaintext)+aead.Overhead())
	if _, err := io.ReadFull(b.rand, nonce); err != nil {
		return "", fmt.Errorf("secret: reading a nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, plaintext, []byte(context))
	return prefixK1 + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// Open decrypts a sealed value for its context.
func (b *Box) Open(stored, context string) ([]byte, error) {
	pt, _, err := b.OpenWithKey(stored, context)
	return pt, err
}

// OpenWithKey is Open that also says which key opened the value: 0 for the
// current secret, i for the i-th previous one (`klog secrets status`).
func (b *Box) OpenWithKey(stored, context string) ([]byte, int, error) {
	body, ok := strings.CutPrefix(stored, prefixK1)
	if !ok {
		return nil, -1, ErrFormat
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil {
		return nil, -1, ErrFormat
	}
	for i, aead := range b.aeads {
		if len(raw) < aead.NonceSize()+aead.Overhead() {
			return nil, -1, ErrFormat
		}
		nonce, ct := raw[:aead.NonceSize()], raw[aead.NonceSize():]
		if pt, err := aead.Open(nil, nonce, ct, []byte(context)); err == nil {
			if pt == nil {
				pt = []byte{}
			}
			return pt, i, nil
		}
	}
	return nil, -1, ErrOpen
}

// MAC is HMAC-SHA256 over parts. Each part is length-prefixed, so ("ab",
// "c") and ("a", "bc") never collide.
func MAC(key []byte, parts ...string) []byte {
	h := hmac.New(sha256.New, key)
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return h.Sum(nil)
}

// MACEqual compares two MACs in constant time.
func MACEqual(a, b []byte) bool { return hmac.Equal(a, b) }
