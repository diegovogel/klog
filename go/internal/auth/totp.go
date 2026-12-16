package auth

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"strings"
	"time"
)

// TOTP is RFC 4226 (HOTP) and RFC 6238 (TOTP) with the parameters the PHP
// app gets from pragmarx/google2fa: HMAC-SHA1, 6 digits, 30-second steps,
// and one step either side of now (verifyKey($secret, $code, 1)). A code
// may be used again within its window (D13). Ported from the
// laravel-compat spike's totp.go.

const (
	totpDigits = 6
	totpPeriod = 30 // seconds
	totpWindow = 1  // steps accepted either side of the current one
)

var totpBase32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// ErrTOTPSecret is a two_factor_secret that is not unpadded base32 of at
// least 16 characters.
var ErrTOTPSecret = errors.New("auth: the TOTP secret is not valid unpadded base32 of at least 16 characters")

// decodeTOTPSecret reads what google2fa stored: unpadded base32, upper-cased
// first (its base32Decode calls strtoupper), 16 characters (google2fa v8,
// 80 bits) or 32 (v9 and Go, 160 bits).
func decodeTOTPSecret(secret string) ([]byte, error) {
	if len(secret) < 16 {
		return nil, ErrTOTPSecret
	}
	key, err := totpBase32.DecodeString(strings.ToUpper(secret))
	if err != nil {
		return nil, ErrTOTPSecret
	}
	return key, nil
}

// NewTOTPSecret is a fresh 160-bit secret as 32 base32 characters, the size
// RFC 4226 section 4 recommends and google2fa v9 generates.
func NewTOTPSecret(r io.Reader) (string, error) {
	b := make([]byte, 20)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return totpBase32.EncodeToString(b), nil
}

// hotp is RFC 4226 section 5.3, over any hash and digit count (the RFC
// 6238 vectors use 8 digits and three hashes).
func hotp(h func() hash.Hash, key []byte, counter uint64, digits int) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(h, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for range digits {
		mod *= 10
	}
	out := make([]byte, digits)
	v := bin % mod
	for i := digits - 1; i >= 0; i-- {
		out[i] = byte('0' + v%10)
		v /= 10
	}
	return string(out)
}

// TOTPCode is the 6-digit code of the base32 secret for the 30-second step
// containing t.
func TOTPCode(secret string, t time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	return hotp(sha1.New, key, uint64(t.Unix())/totpPeriod, totpDigits), nil
}

// TOTPVerify reports whether code is valid at t for the base32 secret: the
// previous, current or next step, as google2fa's verifyKey($secret, $code,
// 1). Every candidate is computed and compared in constant time.
func TOTPVerify(secret, code string, t time.Time) bool {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return false
	}
	step := t.Unix() / totpPeriod
	ok := 0
	for d := int64(-totpWindow); d <= totpWindow; d++ {
		c := step + d
		if c < 0 {
			continue
		}
		ok |= subtle.ConstantTimeCompare([]byte(hotp(sha1.New, key, uint64(c), totpDigits)), []byte(code))
	}
	return ok == 1
}

// TOTPURI is the otpauth URI exactly as google2fa's getQRCodeUrl builds it:
//
//	otpauth://totp/{issuer}:{account}?secret={secret}&issuer={issuer}&algorithm=SHA1&digits=6&period=30
//
// with PHP's rawurlencode escaping of issuer and account.
func TOTPURI(issuer, account, secret string) string {
	return "otpauth://totp/" + rawURLEncode(issuer) + ":" + rawURLEncode(account) +
		"?secret=" + secret +
		"&issuer=" + rawURLEncode(issuer) +
		"&algorithm=SHA1&digits=6&period=30"
}

// rawURLEncode is PHP's rawurlencode: every byte but A-Z a-z 0-9 - _ . ~
// becomes %XX with upper-case hex. url.PathEscape leaves $&+,/:;=@ alone
// and url.QueryEscape writes a space as "+", so neither matches.
func rawURLEncode(s string) string {
	const hexdigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexdigits[c>>4])
		b.WriteByte(hexdigits[c&15])
	}
	return b.String()
}
