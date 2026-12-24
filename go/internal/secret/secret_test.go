package secret

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func seeded(n byte) *rand.ChaCha8 { return rand.NewChaCha8([32]byte{n}) }

func key(t testing.TB, fill byte) Key {
	t.Helper()
	k, err := ParseKey(New(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, KeySize))))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func box(t testing.TB, current Key, previous ...Key) *Box {
	t.Helper()
	b, err := NewBox(seeded(1), current, previous...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func seal(t testing.TB, b *Box, pt, ctx string) string {
	t.Helper()
	s, err := b.Seal([]byte(pt), ctx)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestValue_NeverPrints(t *testing.T) {
	v := New("hunter2-very-secret")
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "secret_value", v, "nested", struct{ S Value }{v})
	js, _ := json.Marshal(map[string]any{"v": v})
	text, _ := v.MarshalText()
	outputs := []string{
		fmt.Sprint(v), fmt.Sprintf("%v %+v %#v %s %q %d %x %X", v, v, v, v, v, v, v, v),
		fmt.Sprintf("%v", struct{ S Value }{v}), logged.String(), string(js), string(text),
	}
	for _, out := range outputs {
		if strings.Contains(out, "hunter2") {
			t.Errorf("secret printed: %s", out)
		}
	}
	if v.Reveal() != "hunter2-very-secret" || v.IsZero() || !New("").IsZero() || !(Value{}).IsZero() {
		t.Error("Reveal or IsZero wrong")
	}
}

// fmt cannot call a method on a value in an unexported field, so it prints
// that value's own fields: they must not hold the secret.
func TestValue_NeverPrintsFromAnUnexportedField(t *testing.T) {
	type holder struct {
		Exported Value
		hidden   Value
		key      Key
		Key      Key
	}
	raw := bytes.Repeat([]byte("K"), KeySize)
	k, err := ParseKey(New(base64.StdEncoding.EncodeToString(raw)))
	if err != nil {
		t.Fatal(err)
	}
	h := holder{Exported: New("SUPERSECRET"), hidden: New("SUPERSECRET"), key: k, Key: k}
	var text, js bytes.Buffer
	slog.New(slog.NewTextHandler(&text, nil)).Info("x", "h", h, "k", k)
	slog.New(slog.NewJSONHandler(&js, nil)).Info("x", "h", h, "k", k)
	outputs := []string{
		fmt.Sprintf("%v %+v %#v", h, h, h),
		fmt.Sprintf("%v %+v %#v %s %q %d %x %X", k, k, k, k, k, k, k, k),
		fmt.Sprint(&h), text.String(), js.String(),
	}
	for _, out := range outputs {
		if strings.Contains(out, "SUPERSECRET") || strings.Contains(out, string(raw[:8])) ||
			strings.Contains(out, "75 75 75") || strings.Contains(out, "4b4b4b") || strings.Contains(out, "4B4B4B") {
			t.Errorf("secret printed: %s", out)
		}
	}
}

func TestParseKey(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	if _, err := ParseKey(New(good)); err != nil {
		t.Fatalf("good key refused: %v", err)
	}
	for _, bad := range []string{"", "base64:" + good, good[:len(good)-1], base64.StdEncoding.EncodeToString(make([]byte, 31)),
		base64.StdEncoding.EncodeToString(make([]byte, 33)), base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0xfb}, 32))} {
		if _, err := ParseKey(New(bad)); !errors.Is(err, ErrKey) {
			t.Errorf("ParseKey(%q) = %v, want ErrKey", bad, err)
		}
	}
}

func TestSubkey_DistinctPerLabelAndStable(t *testing.T) {
	k := key(t, 1)
	seen := map[string]string{}
	for _, l := range []string{LabelColumns, LabelSession, LabelRemember, LabelEmailCode} {
		s := string(k.Subkey(l))
		if len(s) != KeySize {
			t.Fatalf("%s: %d bytes", l, len(s))
		}
		if other, ok := seen[s]; ok {
			t.Fatalf("%s and %s derive the same key", l, other)
		}
		seen[s] = l
		if string(k.Subkey(l)) != s {
			t.Fatalf("%s: not deterministic", l)
		}
	}
	if bytes.Equal(key(t, 2).Subkey(LabelColumns), k.Subkey(LabelColumns)) {
		t.Fatal("two secrets derive the same subkey")
	}
}

// The k1 format is read back by every later binary, so its derivation and
// byte layout are pinned by fixed vectors. The subkeys were computed apart
// from this code (HKDF-SHA256 by hand: HMAC with a zero salt, then one
// expand block with the label as info), and the sealed value with the
// standard library's AES-GCM under the columns subkey, nonce 00..0b.
func TestBox_KnownAnswer(t *testing.T) {
	raw := make([]byte, KeySize)
	for i := range raw {
		raw[i] = byte(i)
	}
	k, err := ParseKey(New(base64.StdEncoding.EncodeToString(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for label, want := range map[string]string{
		LabelColumns:   "71f9451cde93e024aa57e580d957352ee3c903d638065d8d9ddc3dc6561789b8",
		LabelSession:   "8e89ef3c1487f5c11fbd7ef6c2626632fdf29e9570cf201697f65b906974b942",
		LabelRemember:  "e201b04d27f0472f20437e93a7518f55564ea01dea0200fa0eb8cae1c0919491",
		LabelEmailCode: "89c59d453525fa2e23d54e5e4904ef0b9cd5404c3f10af225752f2540839a5dc",
	} {
		if got := hex.EncodeToString(k.Subkey(label)); got != want {
			t.Errorf("Subkey(%s) = %s, want %s", label, got, want)
		}
	}
	const (
		ctx    = "users.two_factor_secret:42"
		plain  = "JBSWY3DPEHPK3PXP"
		sealed = "k1:AAECAwQFBgcICQoLLB2Ty5QI8eL3PhgQN5MhdZ8FWzWn7YNzD2w83H-1Nj4"
	)
	b, err := NewBox(bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}), k)
	if err != nil {
		t.Fatal(err)
	}
	if got := seal(t, b, plain, ctx); got != sealed {
		t.Errorf("Seal = %s, want %s", got, sealed)
	}
	if got, err := b.Open(sealed, ctx); err != nil || string(got) != plain {
		t.Errorf("Open(%s) = %q, %v; want %q", sealed, got, err, plain)
	}
}

func TestBox_RoundTripAndShape(t *testing.T) {
	b := box(t, key(t, 0xA1))
	const ctx = "users.two_factor_secret:42"
	shape := regexp.MustCompile(`^k1:[A-Za-z0-9_-]+$`)
	for _, pt := range []string{"", "JBSWY3DPEHPK3PXP", `["$2y$12$abc","$2y$12$def"]`, "pässwörd 日本語 🔐"} {
		s := seal(t, b, pt, ctx)
		if !shape.MatchString(s) {
			t.Fatalf("shape: %q", s)
		}
		got, err := b.Open(s, ctx)
		if err != nil || string(got) != pt {
			t.Fatalf("%q: %q %v", pt, got, err)
		}
		if s == seal(t, b, pt, ctx) {
			t.Fatal("two seals of the same value are identical (nonce reuse)")
		}
	}
}

func TestBox_Rejects(t *testing.T) {
	b := box(t, key(t, 0xA1))
	other := box(t, key(t, 0xB2))
	const ctx = "users.two_factor_secret:42"
	s := seal(t, b, "JBSWY3DPEHPK3PXP", ctx)
	for _, c := range []string{"users.two_factor_secret:43", "users.two_factor_recovery_codes:42"} {
		if _, err := b.Open(s, c); !errors.Is(err, ErrOpen) {
			t.Errorf("opened under %s: %v", c, err)
		}
	}
	if _, err := other.Open(s, ctx); !errors.Is(err, ErrOpen) {
		t.Errorf("wrong secret: %v", err)
	}
	for _, bad := range []string{"", "k1:", "k2:" + s[3:], s[3:], "k1:!!!", "k1:" + s[3:10], s + "="} {
		if _, err := b.Open(bad, ctx); err == nil {
			t.Errorf("accepted %q", bad)
		}
		// No key is named for a value none opened.
		if _, which, _ := b.OpenWithKey(bad, ctx); which != -1 {
			t.Errorf("%q: key %d", bad, which)
		}
	}
	if _, which, _ := other.OpenWithKey(s, ctx); which != -1 {
		t.Errorf("wrong secret: key %d", which)
	}
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	for i := 3; i < len(s); i++ {
		for _, r := range alphabet {
			if byte(r) == s[i] {
				continue
			}
			m := []byte(s)
			m[i] = byte(r)
			if _, err := b.Open(string(m), ctx); err == nil {
				t.Fatalf("tamper at %d accepted", i)
			}
		}
	}
}

func TestBox_RotationOpensOldAndSealsNew(t *testing.T) {
	a, bk := key(t, 0xA1), key(t, 0xB2)
	old := box(t, a)
	s := seal(t, old, "JBSWY3DPEHPK3PXP", "c")
	rotated := box(t, bk, a)
	got, which, err := rotated.OpenWithKey(s, "c")
	if err != nil || string(got) != "JBSWY3DPEHPK3PXP" || which != 1 {
		t.Fatalf("old value after rotation: %q key %d %v", got, which, err)
	}
	if _, which, _ := rotated.OpenWithKey(seal(t, rotated, "x", "c"), "c"); which != 0 {
		t.Fatalf("new seal opened by key %d", which)
	}
	if _, err := old.Open(seal(t, rotated, "x", "c"), "c"); !errors.Is(err, ErrOpen) {
		t.Fatal("new writes still use the old secret")
	}
	if _, err := NewBox(seeded(1), Key{}); !errors.Is(err, ErrKey) {
		t.Fatalf("zero key accepted: %v", err)
	}
	if _, err := NewBox(nil, a); err == nil {
		t.Fatal("nil random source accepted")
	}
}

func TestBox_SealFailsWhenRandomFails(t *testing.T) {
	b, err := NewBox(bytes.NewReader(make([]byte, 5)), key(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Seal([]byte("x"), "c"); err == nil {
		t.Fatal("sealed with a short nonce")
	}
}

func TestMAC_PartsAreFramed(t *testing.T) {
	k := []byte("k")
	if MACEqual(MAC(k, "ab", "c"), MAC(k, "a", "bc")) {
		t.Fatal("framing collision")
	}
	if !MACEqual(MAC(k, "1", "123456"), MAC(k, "1", "123456")) || MACEqual(MAC(k, "1"), MAC([]byte("other"), "1")) {
		t.Fatal("MAC not deterministic or key ignored")
	}
}

// The framing is a stored format: codes and cookies MACed with it must still
// verify after a deploy. The answer was computed with Python's hmac, each
// part behind its length as eight big-endian bytes. Every part counts, not
// only the lengths.
func TestMAC_KnownAnswer(t *testing.T) {
	k := bytes.Repeat([]byte{7}, 32)
	const want = "6073d5bcf26efd7ddc06c90652db47666a35e5fce22c4a3632375cb436a2611d"
	if got := hex.EncodeToString(MAC(k, "ab", "c")); got != want {
		t.Fatalf("MAC = %s", got)
	}
	if MACEqual(MAC(k, "ab", "c"), MAC(k, "xy", "c")) {
		t.Fatal("the first part does not count")
	}
}

// A byte past the last whole copy of the alphabet is thrown away: keeping it
// would make the first characters likelier than the others.
func TestRandom_RejectsTheUnevenTail(t *testing.T) {
	// 62 characters fit four times into 0..247, ten digits into 0..249.
	in := append([]byte{248, 249, 255, 247, 0, 61, 62}, make([]byte, 32)...)
	if s, err := Alphanumeric(bytes.NewReader(in), 5); err != nil || s != "9A9AA" {
		t.Errorf("Alphanumeric = %q, %v", s, err)
	}
	in = append([]byte{250, 255, 249, 0, 10, 19}, make([]byte, 32)...)
	if s, err := Digits(bytes.NewReader(in), 4); err != nil || s != "9009" {
		t.Errorf("Digits = %q, %v", s, err)
	}
}

// Without randomness there is no value at all, never an empty one that
// passes for a token.
func TestRandom_FailingReader(t *testing.T) {
	broken := iotest.ErrReader(iotest.ErrTimeout)
	if b, err := Bytes(broken, 8); err == nil || b != nil {
		t.Errorf("Bytes = %x, %v", b, err)
	}
	if s, err := Token(broken, 8); err == nil || s != "" {
		t.Errorf("Token = %q, %v", s, err)
	}
	if s, err := UUID7(broken, time.Unix(0, 0)); err == nil || s != "" {
		t.Errorf("UUID7 = %q, %v", s, err)
	}
}

// The zero Key derives nothing: a subkey of no secret would be guessable.
func TestSubkey_ZeroKeyPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a zero Key gave a subkey")
		}
	}()
	Key{}.Subkey(LabelSession)
}

// Every bit of both UUIDs comes from the reader (and the time), at its own
// place: these are the exact values for bytes counting up.
func TestUUID_EveryByteInItsPlace(t *testing.T) {
	up := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	if u, err := UUID4(bytes.NewReader(up)); err != nil || u != "00112233-4455-4677-8899-aabbccddeeff" {
		t.Errorf("UUID4 = %q, %v", u, err)
	}
	// The ten random bytes of a version 7 are read into its last ten; the
	// version and variant fields keep what their bits leave of them.
	at := time.UnixMilli(0x0102030405ab)
	in := []byte{0x1f, 0x11, 0xff, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99}
	if u, err := UUID7(bytes.NewReader(in), at); err != nil || u != "01020304-05ab-7f11-bf33-445566778899" {
		t.Errorf("UUID7 = %q, %v", u, err)
	}
	// With no bit set by the reader, only the version and variant are.
	if u, err := UUID7(bytes.NewReader(make([]byte, 10)), time.UnixMilli(0)); err != nil || u != "00000000-0000-7000-8000-000000000000" {
		t.Errorf("UUID7 of zeros = %q, %v", u, err)
	}
}

func TestRandom_AlphabetsAndLengths(t *testing.T) {
	r := seeded(9)
	for _, n := range []int{0, 5, 40, 60, 64} {
		s, err := Alphanumeric(r, n)
		if err != nil || len(s) != n || !regexp.MustCompile(`^[A-Za-z0-9]*$`).MatchString(s) {
			t.Fatalf("Alphanumeric(%d) = %q, %v", n, s, err)
		}
	}
	d, err := Digits(r, 6)
	if err != nil || !regexp.MustCompile(`^[0-9]{6}$`).MatchString(d) {
		t.Fatalf("Digits = %q, %v", d, err)
	}
	tok, err := Token(r, 32)
	if err != nil || !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(tok) {
		t.Fatalf("Token = %q, %v", tok, err)
	}
	if _, err := Alphanumeric(bytes.NewReader(nil), 4); err == nil {
		t.Fatal("no error from an empty reader")
	}
	if _, err := Alphanumeric(r, -1); err == nil {
		t.Fatal("negative length accepted")
	}
}

func TestRandom_DigitsAreUniform(t *testing.T) {
	counts := map[rune]int{}
	s, err := Digits(seeded(3), 100000)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range s {
		counts[c]++
	}
	for c := '0'; c <= '9'; c++ {
		if n := counts[c]; n < 9500 || n > 10500 {
			t.Errorf("digit %c drawn %d times of 100000", c, n)
		}
	}
}

func TestUUID7_LayoutAndTime(t *testing.T) {
	at := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	u, err := UUID7(seeded(4), at)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(u) {
		t.Fatalf("UUID7 = %q", u)
	}
	ms := fmt.Sprintf("%012x", at.UnixMilli())
	if strings.ReplaceAll(u, "-", "")[:12] != ms {
		t.Fatalf("UUID7 %q does not start with the time %s", u, ms)
	}
	if u2, _ := UUID7(seeded(5), at); u2 == u {
		t.Fatal("same UUID from different randomness")
	}
}

func FuzzBoxOpen(f *testing.F) {
	b := box(f, key(f, 0xA1))
	f.Add(seal(f, b, "JBSWY3DPEHPK3PXP", "ctx"), "ctx")
	f.Add("k1:", "")
	f.Add("k1:AAAA", "ctx")
	f.Add("k1:!!!!", "ctx")
	f.Add("k2:AAAA", "ctx")
	f.Add(seal(f, b, "x", "ctx"), "another")
	f.Fuzz(func(t *testing.T, stored, ctx string) {
		pt, err := b.Open(stored, ctx)
		if err != nil {
			return
		}
		again, err := b.Open(seal(t, b, string(pt), ctx), ctx)
		if err != nil || !bytes.Equal(again, pt) {
			t.Fatal("an accepted value does not round-trip")
		}
	})
}
