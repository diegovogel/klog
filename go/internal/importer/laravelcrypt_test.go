package importer

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
)

// cryptGolden is testdata/golden/laravel_crypt.json.
type cryptGolden struct {
	Data struct {
		Keys struct {
			Current   string `json:"current"`
			Previous  string `json:"previous"`
			Unrelated string `json:"unrelated"`
		} `json:"keys"`
		Encrypted []struct {
			Name         string   `json:"name"`
			Cast         string   `json:"cast"`
			Key          string   `json:"key"`
			Payload      string   `json:"payload"`
			PlaintextB64 string   `json:"plaintext_b64"`
			List         []string `json:"list"`
		} `json:"encrypted"`
		Rejected []struct {
			Name      string `json:"name"`
			Payload   string `json:"payload"`
			PHPResult string `json:"php_result"`
		} `json:"rejected"`
	} `json:"data"`
}

func loadCryptGolden(tb testing.TB) (*cryptGolden, *keyring) {
	tb.Helper()
	var g cryptGolden
	readGolden(tb, "laravel_crypt.json", &g)
	kr, err := newKeyring("base64:"+base64.StdEncoding.EncodeToString([]byte(g.Data.Keys.Current)), g.Data.Keys.Previous)
	if err != nil {
		tb.Fatal(err)
	}
	return &g, kr
}

func TestLaravelDecrypt_OpensWhatPHPStored(t *testing.T) {
	g, kr := loadCryptGolden(t)
	if len(g.Data.Encrypted) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range g.Data.Encrypted {
		t.Run(c.Name, func(t *testing.T) {
			want, _ := base64.StdEncoding.DecodeString(c.PlaintextB64)
			got, err := kr.decrypt(c.Payload)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("decrypt = %q, %v; want %q", got, err, want)
			}
			if c.Cast == "encrypted:array" {
				list, err := kr.decryptStringList(c.Payload)
				want := c.List
				if want == nil {
					want = []string{}
				}
				if err != nil || !slices.Equal(list, want) {
					t.Fatalf("decryptStringList = %q, %v; want %q", list, err, want)
				}
			}
		})
	}
}

func TestLaravelDecrypt_RefusesWhatPHPRefuses(t *testing.T) {
	g, kr := loadCryptGolden(t)
	byMessage := map[string]error{
		"The payload is invalid.": errCryptPayload,
		"The MAC is invalid.":     errCryptMAC,
		"Unable to use tag because the cipher algorithm does not support AEAD.": errCryptTag,
		"Could not decrypt the data.":                                           errCryptDecrypt,
	}
	for _, c := range g.Data.Rejected {
		t.Run(c.Name, func(t *testing.T) {
			want, ok := byMessage[c.PHPResult]
			if !ok {
				t.Fatalf("no Go error for PHP's %q", c.PHPResult)
			}
			if _, err := kr.decrypt(c.Payload); !errors.Is(err, want) {
				t.Fatalf("decrypt: %v, want %v (PHP: %s)", err, want, c.PHPResult)
			}
		})
	}
}

func TestLaravelKeyring_PreviousKeysAndParsing(t *testing.T) {
	g, _ := loadCryptGolden(t)
	only, err := newKeyring(g.Data.Keys.Current, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Data.Encrypted {
		_, err := only.decrypt(c.Payload)
		if (c.Key == "previous") != errors.Is(err, errCryptMAC) {
			t.Errorf("%s with the current key only: %v", c.Name, err)
		}
	}
	for _, bad := range []string{"short", "base64:!!", "base64:" + base64.StdEncoding.EncodeToString([]byte("16-bytes-long!!!"))} {
		if _, err := parseLaravelKey(bad); err == nil {
			t.Errorf("parseLaravelKey(%q) accepted", bad)
		}
	}
	if _, err := newKeyring(g.Data.Keys.Current, ",0,"+g.Data.Keys.Previous); err != nil {
		t.Errorf("empty and \"0\" entries are dropped, as PHP's array_filter: %v", err)
	}
}

func TestLaravelKeyring_NeverPrints(t *testing.T) {
	g, kr := loadCryptGolden(t)
	type holder struct {
		kr  *keyring
		val keyring
		Exp *keyring
	}
	h := holder{kr, *kr, kr}
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "h", h, "kr", kr)
	outputs := []string{
		fmt.Sprintf("%v %+v %#v", h, h, h), fmt.Sprintf("%v %+v %#v %s %x %d", kr, kr, kr, kr, kr, kr),
		fmt.Sprintf("%v %x", *kr, *kr), logged.String(),
	}
	cur := []byte(g.Data.Keys.Current)
	for _, out := range outputs {
		if strings.Contains(out, string(cur[:12])) || strings.Contains(out, fmt.Sprintf("%x", cur[:6])) ||
			strings.Contains(out, fmt.Sprint(cur[:4])[1:len(fmt.Sprint(cur[:4]))-1]) {
			t.Errorf("key printed: %s", out)
		}
	}
}

// The envelope's fields as PHP's validPayload reads them: iv, value and mac
// are required strings, tag may be left out or null, and nothing else may
// stand in for a string.
func TestLaravelDecrypt_EnvelopeFields(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	kr, err := newKeyring("base64:"+base64.StdEncoding.EncodeToString(key), "")
	if err != nil {
		t.Fatal(err)
	}
	var good map[string]any
	raw, err := strictBase64.DecodeString(encryptForTest(key, bytes.Repeat([]byte{9}, 16), []byte("secret")))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &good); err != nil {
		t.Fatal(err)
	}
	const absent = "absent"
	open := func(field string, value any) (string, error) {
		m := maps.Clone(good)
		if value == absent {
			delete(m, field)
		} else {
			m[field] = value
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		pt, err := kr.decrypt(base64.StdEncoding.EncodeToString(b))
		return string(pt), err
	}
	for _, value := range []any{absent, nil, ""} {
		if pt, err := open("tag", value); err != nil || pt != "secret" {
			t.Errorf("tag %v: %q, %v", value, pt, err)
		}
	}
	if _, err := open("tag", 5); !errors.Is(err, errCryptPayload) {
		t.Errorf("a numeric tag: %v", err)
	}
	for _, field := range []string{"iv", "value", "mac"} {
		for _, value := range []any{absent, nil, 5} {
			if _, err := open(field, value); !errors.Is(err, errCryptPayload) {
				t.Errorf("%s %v: %v", field, value, err)
			}
		}
	}
}

// A padding byte larger than a block is refused, even where that many bytes
// of it are there; and a value that does not open is an error, never an
// empty list.
func TestLaravelDecrypt_PaddingAndListErrors(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	kr, err := newKeyring("base64:"+base64.StdEncoding.EncodeToString(key), "")
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	iv := bytes.Repeat([]byte{9}, 16)
	ct := bytes.Repeat([]byte{17}, 32)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, ct)
	if pt, err := kr.decrypt(payloadForTest(key, iv, ct)); !errors.Is(err, errCryptDecrypt) {
		t.Errorf("a pad of 17: %q, %v", pt, err)
	}
	if list, err := kr.decryptStringList("not a payload"); err == nil {
		t.Errorf("a bad payload read as %q", list)
	}
}

// FuzzLaravelDecrypt: arbitrary payloads never panic, what encryptForTest
// writes always round-trips, and a payload carrying a valid MAC over
// arbitrary ciphertext bytes reaches CBC decryption and the padding check:
// it either opens to a plaintext that encrypts back to the same payload, or
// is refused as PHP refuses bad padding ("Could not decrypt the data.").
func FuzzLaravelDecrypt(f *testing.F) {
	g, kr := loadCryptGolden(f)
	for _, c := range g.Data.Encrypted {
		f.Add(c.Payload, []byte("x"), []byte{})
	}
	for _, c := range g.Data.Rejected {
		f.Add(c.Payload, []byte{}, bytes.Repeat([]byte{0}, 16))
	}
	f.Add("", []byte{}, bytes.Repeat([]byte{0x10}, 15))
	key := []byte(g.Data.Keys.Current)
	iv := bytes.Repeat([]byte{9}, 16)
	f.Fuzz(func(t *testing.T, payload string, plaintext, ciphertext []byte) {
		_, _ = kr.decrypt(payload)
		_, _ = kr.decryptStringList(payload)
		got, err := kr.decrypt(encryptForTest(key, iv, plaintext))
		if err != nil || !bytes.Equal(got, plaintext) {
			t.Fatalf("round trip of %q: %q, %v", plaintext, got, err)
		}
		macValid := payloadForTest(key, iv, ciphertext)
		pt, err := kr.decrypt(macValid)
		switch {
		case err == nil && encryptForTest(key, iv, pt) != macValid:
			t.Fatalf("ciphertext %x opened to %q, which does not encrypt back to it", ciphertext, pt)
		case err != nil && !errors.Is(err, errCryptDecrypt):
			t.Fatalf("ciphertext %x with a valid MAC: %v, want errCryptDecrypt", ciphertext, err)
		}
	})
}

// encryptForTest writes a value in Laravel's format, for the fuzzer's
// round trip. The importer never writes this format.
func encryptForTest(key, iv, plaintext []byte) string {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	n := aes.BlockSize - len(plaintext)%aes.BlockSize
	padded := append(append([]byte{}, plaintext...), bytes.Repeat([]byte{byte(n)}, n)...)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return payloadForTest(key, iv, ct)
}

// payloadForTest wraps raw ciphertext bytes in Laravel's envelope with a
// valid MAC, whatever the bytes are.
func payloadForTest(key, iv, ciphertext []byte) string {
	ivB64 := strictBase64.EncodeToString(iv)
	value := strictBase64.EncodeToString(ciphertext)
	// Field order and unescaped slashes match PHP's json_encode(compact('iv','value','mac','tag'), JSON_UNESCAPED_SLASHES).
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(struct {
		IV    string `json:"iv"`
		Value string `json:"value"`
		MAC   string `json:"mac"`
		Tag   string `json:"tag"`
	}{ivB64, value, string(macHex(key, ivB64, value)), ""})
	return strictBase64.EncodeToString(bytes.TrimRight(buf.Bytes(), "\n"))
}
