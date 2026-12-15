// This file reads values written by Laravel's Encrypter
// (Illuminate\Encryption\Encrypter, cipher AES-256-CBC), which is what the
// Eloquent casts 'encrypted' and 'encrypted:array' store in the database.
//
// Wire format, from vendor/laravel/framework's Encrypter and pinned by
// testdata/golden/laravel_crypt.json, which PHP writes through the User
// model's casts:
//
//	column  = base64( JSON )                               standard alphabet, padded
//	JSON    = {"iv":IV,"value":VALUE,"mac":MAC,"tag":""}   JSON_UNESCAPED_SLASHES
//	IV      = base64( 16 random bytes )
//	VALUE   = base64( AES-256-CBC( key, iv, PKCS#7(plaintext) ) )
//	MAC     = lowercase hex( HMAC-SHA256( key, IV || VALUE ) )   over the base64 TEXT
//	tag     = "" for CBC (only set for the GCM ciphers, which Klog does not use)
//
// The plaintext is NOT PHP-serialized for the casts: Eloquent calls
// encrypt($value, false). 'encrypted' stores the raw string; 'encrypted:array'
// stores json_encode($array) with default flags ("/" is written as "\/").
//
// It goes with the importer after cutover.

package importer

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/diegovogel/klog/internal/secret"
)

var (
	// errCryptPayload mirrors Laravel's "The payload is invalid."
	errCryptPayload = errors.New("laravel decrypt: the payload is invalid")
	// errCryptMAC mirrors Laravel's "The MAC is invalid."
	errCryptMAC = errors.New("laravel decrypt: the MAC is invalid")
	// errCryptTag mirrors Laravel's "Unable to use tag because the cipher algorithm does not support AEAD."
	errCryptTag = errors.New("laravel decrypt: payload carries an AEAD tag, but the cipher is AES-256-CBC")
	// errCryptDecrypt mirrors Laravel's "Could not decrypt the data."
	errCryptDecrypt = errors.New("laravel decrypt: could not decrypt the data")
)

const laravelKeySize = 32 // AES-256-CBC

// strictBase64 rejects non-canonical base64 (stray characters, wrong padding bits).
// PHP's base64_decode is lenient, but everything Laravel writes is canonical.
var strictBase64 = base64.StdEncoding.Strict()

// keyring holds the current key followed by any previous keys, in the order
// Laravel tries them: APP_KEY first, then APP_PREVIOUS_KEYS left to right.
//
// It prints only secret.Redacted, and each key sits behind a pointer, so a
// keyring held in an unexported field prints addresses, not key bytes.
type keyring struct {
	keys []*[]byte
}

func (keyring) String() string             { return secret.Redacted }
func (keyring) GoString() string           { return secret.Redacted }
func (keyring) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(secret.Redacted)) }
func (keyring) LogValue() slog.Value       { return slog.StringValue(secret.Redacted) }

// parseLaravelKey turns one APP_KEY style value into raw key bytes, the way
// EncryptionServiceProvider::parseKey does: a "base64:" prefix means the rest
// is base64, anything else is used as raw bytes. The result must be 32 bytes.
func parseLaravelKey(s string) ([]byte, error) {
	var key []byte
	if rest, ok := strings.CutPrefix(s, "base64:"); ok {
		b, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return nil, fmt.Errorf("laravel decrypt: APP_KEY has a base64: prefix but is not base64: %w", err)
		}
		key = b
	} else {
		key = []byte(s)
	}
	if len(key) != laravelKeySize {
		return nil, fmt.Errorf("laravel decrypt: key is %d bytes, AES-256-CBC needs %d", len(key), laravelKeySize)
	}
	return key, nil
}

// newKeyring builds a keyring from APP_KEY and the raw APP_PREVIOUS_KEYS
// value (comma separated, empty entries dropped, as config/app.php does).
func newKeyring(appKey, previousKeys string) (*keyring, error) {
	k, err := parseLaravelKey(appKey)
	if err != nil {
		return nil, err
	}
	kr := &keyring{keys: []*[]byte{&k}}
	for _, p := range strings.Split(previousKeys, ",") {
		if p == "" || p == "0" { // PHP array_filter drops "" and "0"
			continue
		}
		pk, err := parseLaravelKey(p)
		if err != nil {
			return nil, fmt.Errorf("previous key: %w", err)
		}
		kr.keys = append(kr.keys, &pk)
	}
	return kr, nil
}

type cryptEnvelope struct {
	iv    []byte // decoded, 16 bytes
	ivB64 string // as written, MAC input
	value string // base64 text as written, MAC input
	mac   string // lowercase hex as written
}

func parseCryptPayload(payload string) (*cryptEnvelope, error) {
	raw, err := strictBase64.DecodeString(payload)
	if err != nil {
		return nil, errCryptPayload
	}
	// A map of raw messages keeps field names case-sensitive, like PHP.
	// (Decoding into a struct would also accept "IV" or "Mac".)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, errCryptPayload
	}
	str := func(name string, required bool) (string, bool) {
		rm, ok := fields[name]
		if !ok || string(rm) == "null" {
			return "", !required
		}
		var s string
		if json.Unmarshal(rm, &s) != nil {
			return "", false
		}
		return s, true
	}
	ivB64, ok1 := str("iv", true)
	value, ok2 := str("value", true)
	mac, ok3 := str("mac", true)
	tag, ok4 := str("tag", false)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return nil, errCryptPayload
	}
	iv, err := strictBase64.DecodeString(ivB64)
	if err != nil || len(iv) != aes.BlockSize {
		return nil, errCryptPayload
	}
	if tag != "" {
		return nil, errCryptTag
	}
	return &cryptEnvelope{iv: iv, ivB64: ivB64, value: value, mac: mac}, nil
}

func macHex(key []byte, ivB64, value string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(ivB64))
	h.Write([]byte(value))
	out := make([]byte, hex.EncodedLen(sha256.Size))
	hex.Encode(out, h.Sum(nil))
	return out
}

// decrypt authenticates and decrypts one stored value and returns the raw
// plaintext bytes. The MAC is checked in constant time before any decryption.
func (kr *keyring) decrypt(payload string) ([]byte, error) {
	env, err := parseCryptPayload(payload)
	if err != nil {
		return nil, err
	}
	// Find the key whose MAC matches. Every key is tried, with no early exit,
	// so timing does not reveal which key (if any) matched. The comparison is
	// on the hex text, case-sensitive, exactly like PHP's hash_equals().
	var key []byte
	found := 0
	for _, kp := range kr.keys {
		k := *kp
		match := subtle.ConstantTimeCompare(macHex(k, env.ivB64, env.value), []byte(env.mac))
		if match == 1 && found == 0 {
			key = k
		}
		found |= match
	}
	if found == 0 {
		return nil, errCryptMAC
	}
	ct, err := strictBase64.DecodeString(env.value)
	if err != nil || len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return nil, errCryptDecrypt
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errCryptDecrypt
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, env.iv).CryptBlocks(pt, ct)
	return unpadPKCS7(pt)
}

// unpadPKCS7 removes PKCS#7 padding. It only runs after the MAC has verified, so
// it is not a padding oracle; it is still written without data-dependent
// early exits.
func unpadPKCS7(b []byte) ([]byte, error) {
	n := int(b[len(b)-1])
	if n == 0 || n > aes.BlockSize || n > len(b) {
		return nil, errCryptDecrypt
	}
	bad := 0
	for _, c := range b[len(b)-n:] {
		bad |= int(c) ^ n
	}
	if bad != 0 {
		return nil, errCryptDecrypt
	}
	return b[:len(b)-n], nil
}

// decryptStringList is decrypt for the 'encrypted:array' cast when the array
// is a list of strings (two_factor_recovery_codes: a JSON list of bcrypt hashes).
func (kr *keyring) decryptStringList(payload string) ([]string, error) {
	b, err := kr.decrypt(payload)
	if err != nil {
		return nil, err
	}
	return parseStringList(b)
}

// parseStringList reads a decrypted 'encrypted:array' value as a list of
// strings.
func parseStringList(b []byte) ([]string, error) {
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("laravel decrypt: decrypted value is not a JSON list of strings: %w", err)
	}
	if list == nil {
		list = []string{}
	}
	return list, nil
}
