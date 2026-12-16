package secret

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"time"
	"uuid"
)

// Every function here reads from the reader it is given (the app's random
// source, a seeded one in tests) and never from crypto/rand directly.

const alphanumeric = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// Alphanumeric returns n characters from [A-Za-z0-9], uniformly, the
// alphabet of Laravel's Str::random (CSRF tokens 40, remember tokens 60,
// invite and remembered-device tokens 64).
func Alphanumeric(r io.Reader, n int) (string, error) {
	return fromAlphabet(r, n, alphanumeric)
}

// Digits returns n decimal digits, uniformly (TwoFactorService::generateCode
// pads random_int(0, 999999) to 6 digits, which is the same distribution).
func Digits(r io.Reader, n int) (string, error) {
	return fromAlphabet(r, n, "0123456789")
}

// fromAlphabet draws each character by rejection sampling, so no character
// is more likely than another.
func fromAlphabet(r io.Reader, n int, alphabet string) (string, error) {
	if n < 0 {
		return "", fmt.Errorf("secret: negative length %d", n)
	}
	limit := 256 - 256%len(alphabet)
	out := make([]byte, 0, n)
	buf := make([]byte, n+n/4+8)
	for len(out) < n {
		if _, err := io.ReadFull(r, buf); err != nil {
			return "", fmt.Errorf("secret: reading random bytes: %w", err)
		}
		for _, c := range buf {
			if int(c) < limit {
				out = append(out, alphabet[int(c)%len(alphabet)])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out), nil
}

// Bytes returns n random bytes.
func Bytes(r io.Reader, n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, fmt.Errorf("secret: reading random bytes: %w", err)
	}
	return b, nil
}

// Token returns n random bytes as unpadded base64url (the session cookie:
// 32 bytes, architecture 5.1).
func Token(r io.Reader, n int) (string, error) {
	b, err := Bytes(r, n)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// UUID4 returns a random version 4 UUID, the kind Str::uuid() writes
// (media file names): 122 random bits with the version and variant fields
// set, lowercase and hyphenated.
func UUID4(r io.Reader) (string, error) {
	var u [16]byte
	if _, err := io.ReadFull(r, u[:]); err != nil {
		return "", fmt.Errorf("secret: reading random bytes: %w", err)
	}
	u[6] = u[6]&0x0f | 0x40
	u[8] = u[8]&0x3f | 0x80
	// uuid.NewV4 would read crypto/rand, not r.
	return uuid.UUID(u).String(), nil
}

// UUID7 returns a version 7 UUID for time t, the kind Laravel's HasUuids
// writes (Str::uuid7, upload session ids): 48 bits of Unix milliseconds, then
// random bits, with the version and variant fields set.
func UUID7(r io.Reader, t time.Time) (string, error) {
	var u [16]byte
	if _, err := io.ReadFull(r, u[6:]); err != nil {
		return "", fmt.Errorf("secret: reading random bytes: %w", err)
	}
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(t.UnixMilli()))
	copy(u[:6], ms[2:])
	u[6] = u[6]&0x0f | 0x70
	u[8] = u[8]&0x3f | 0x80
	// uuid.NewV7 would read crypto/rand and the wall clock, not r and t.
	return uuid.UUID(u).String(), nil
}
