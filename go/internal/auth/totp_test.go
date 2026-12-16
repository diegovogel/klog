package auth

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"hash"
	"net/url"
	"testing"
	"time"
)

// The RFC vectors and google2fa's parameters (totp.json moves to phase 9
// with the authenticator settings: google2fa is not installed on
// production's PHP).

// totpRFCSecret is base32("12345678901234567890"), the RFC 6238 SHA-1 seed.
const totpRFCSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

// TestTOTP_RFC6238: RFC 6238 Appendix B. The seeds are the ASCII strings of
// the reference code: 20 bytes for SHA-1, 32 for SHA-256, 64 for SHA-512.
func TestTOTP_RFC6238(t *testing.T) {
	seeds := map[string]string{
		"SHA1":   "12345678901234567890",
		"SHA256": "12345678901234567890123456789012",
		"SHA512": "1234567890123456789012345678901234567890123456789012345678901234",
	}
	hashes := map[string]func() hash.Hash{"SHA1": sha1.New, "SHA256": sha256.New, "SHA512": sha512.New}
	vectors := []struct {
		unix int64
		alg  string
		want string
	}{
		{59, "SHA1", "94287082"}, {59, "SHA256", "46119246"}, {59, "SHA512", "90693936"},
		{1111111109, "SHA1", "07081804"}, {1111111109, "SHA256", "68084774"}, {1111111109, "SHA512", "25091201"},
		{1111111111, "SHA1", "14050471"}, {1111111111, "SHA256", "67062674"}, {1111111111, "SHA512", "99943326"},
		{1234567890, "SHA1", "89005924"}, {1234567890, "SHA256", "91819424"}, {1234567890, "SHA512", "93441116"},
		{2000000000, "SHA1", "69279037"}, {2000000000, "SHA256", "90698825"}, {2000000000, "SHA512", "38618901"},
		{20000000000, "SHA1", "65353130"}, {20000000000, "SHA256", "77737706"}, {20000000000, "SHA512", "47863826"},
	}
	for _, v := range vectors {
		if got := hotp(hashes[v.alg], []byte(seeds[v.alg]), uint64(v.unix)/totpPeriod, 8); got != v.want {
			t.Errorf("T=%d %s: got %s, want %s", v.unix, v.alg, got, v.want)
		}
	}
	// The app's 6-digit SHA-1 codes are the last six digits of those.
	for _, v := range vectors {
		if v.alg != "SHA1" {
			continue
		}
		got, err := TOTPCode(totpRFCSecret, time.Unix(v.unix, 0))
		if err != nil || got != v.want[2:] {
			t.Errorf("TOTPCode at %d = %q, %v; want %s", v.unix, got, err, v.want[2:])
		}
	}
}

// TestTOTP_RFC4226: RFC 4226 Appendix D, HOTP for counters 0 to 9.
func TestTOTP_RFC4226(t *testing.T) {
	want := []string{"755224", "287082", "359152", "969429", "338314", "254676", "287922", "162583", "399871", "520489"}
	for c, w := range want {
		if got := hotp(sha1.New, []byte("12345678901234567890"), uint64(c), 6); got != w {
			t.Errorf("counter %d: got %s, want %s", c, got, w)
		}
	}
}

// TestTOTP_WindowOneStep: the previous, current and next step pass, two
// steps away does not, and only an exact 6-digit match counts.
func TestTOTP_WindowOneStep(t *testing.T) {
	at := time.Unix(1111111109, 0)
	for _, c := range []struct {
		offset int64
		want   bool
	}{{-60, false}, {-30, true}, {0, true}, {30, true}, {60, false}} {
		code, err := TOTPCode(totpRFCSecret, time.Unix(1111111109+c.offset, 0))
		if err != nil {
			t.Fatal(err)
		}
		if got := TOTPVerify(totpRFCSecret, code, at); got != c.want {
			t.Errorf("code from %+ds: TOTPVerify = %v, want %v", c.offset, got, c.want)
		}
	}
	for _, bad := range []string{"", "08180", "0818044", "08180a", " 081804", "081804 "} {
		if TOTPVerify(totpRFCSecret, bad, at) {
			t.Errorf("accepted %q", bad)
		}
	}
	// Step 0 has no previous step.
	code, _ := TOTPCode(totpRFCSecret, time.Unix(0, 0))
	if !TOTPVerify(totpRFCSecret, code, time.Unix(10, 0)) {
		t.Error("the first step's code was refused")
	}
}

// TestTOTP_SecretDecoding: what google2fa stored decodes (upper-cased
// first, 16 or 32 characters); anything else is refused, and a fresh
// secret is 32 characters of 160 bits that verifies.
func TestTOTP_SecretDecoding(t *testing.T) {
	key, err := decodeTOTPSecret(totpRFCSecret)
	if err != nil || string(key) != "12345678901234567890" {
		t.Fatalf("decode: %v %q", err, key)
	}
	at := time.Unix(1111111109, 0)
	if !TOTPVerify("gezdgnbvgy3tqojqgezdgnbvgy3tqojq", "081804", at) {
		t.Error("a lower-case secret was refused")
	}
	if k, err := decodeTOTPSecret("JBSWY3DPEHPK3PXP"); err != nil || len(k) != 10 {
		t.Errorf("a 16-character secret: %v, %d bytes", err, len(k))
	}
	for _, bad := range []string{"", "SHORT", "JBSWY3DPEHPK3PX1", "JBSWY3DPEHPK3PXP===="} {
		if _, err := decodeTOTPSecret(bad); err == nil {
			t.Errorf("accepted the secret %q", bad)
		}
		if _, err := TOTPCode(bad, at); err == nil {
			t.Errorf("TOTPCode accepted the secret %q", bad)
		}
		if TOTPVerify(bad, "081804", at) {
			t.Errorf("TOTPVerify accepted the secret %q", bad)
		}
	}

	s, err := NewTOTPSecret(bytes.NewReader(bytes.Repeat([]byte{7}, 20)))
	if err != nil {
		t.Fatal(err)
	}
	k, err := decodeTOTPSecret(s)
	if err != nil || len(s) != 32 || !bytes.Equal(k, bytes.Repeat([]byte{7}, 20)) {
		t.Fatalf("NewTOTPSecret = %q: %v", s, err)
	}
	code, _ := TOTPCode(s, at)
	if !TOTPVerify(s, code, at) {
		t.Fatal("a fresh secret does not verify")
	}
	if _, err := NewTOTPSecret(bytes.NewReader(nil)); err == nil {
		t.Error("a failing random source gave a secret")
	}
}

// TestTOTP_URI: google2fa's getQRCodeUrl, with rawurlencode escaping.
func TestTOTP_URI(t *testing.T) {
	got := TOTPURI("Klog", "diego+test@example.com", "JBSWY3DPEHPK3PXP")
	want := "otpauth://totp/Klog:diego%2Btest%40example.com?secret=JBSWY3DPEHPK3PXP&issuer=Klog&algorithm=SHA1&digits=6&period=30"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	got = TOTPURI("My Klog é", "a@b.co", "JBSWY3DPEHPK3PXP")
	want = "otpauth://totp/My%20Klog%20%C3%A9:a%40b.co?secret=JBSWY3DPEHPK3PXP&issuer=My%20Klog%20%C3%A9&algorithm=SHA1&digits=6&period=30"
	if got != want {
		t.Fatalf("\n got %s\nwant %s", got, want)
	}
	u, err := url.Parse(got)
	if err != nil || u.Scheme != "otpauth" || u.Host != "totp" || u.Query().Get("issuer") != "My Klog é" {
		t.Fatalf("does not parse back: %v %+v", err, u)
	}
}

// TestRememberDays_PHPIntCastTable: PHP 8.5's (int) of a string, as checked with php -r.
func TestRememberDays_PHPIntCastTable(t *testing.T) {
	for in, want := range map[string]int64{
		"1e3": 1000, " 5": 5, "5 ": 5, "5abc": 5, "abc": 0, "12.9": 12, "-3": -3, "+4": 4,
		"99999999999999999999": 9223372036854775807, "-99999999999999999999": -9223372036854775808,
		"1e400": 0, "-1e400": 0, "0x1A": 0, "  1.5e1x": 15, "\n7": 7, "": 0, "0": 0, ".5": 0, "1e": 1,
		"1.": 1, "+.5e1": 5, "9223372036854775807": 9223372036854775807, "9223372036854775808": 9223372036854775807,
		"-9223372036854775808": -9223372036854775808, "1e18": 1000000000000000000, "\f3": 3, "\v3": 3,
		"\x003": 0, " - 3": 0, "3\x00": 3, "１": 0, "0.9999999999999999999": 1, "-0.5": 0,
		"9.2233720368547758e18": 9223372036854775807, "1e308": 9223372036854775807,
		string(bytes.Repeat([]byte("9"), 400)): 0, ".": 0, "-": 0, "e5": 0, "3e+2": 300, "3e-1": 0,
	} {
		if got := phpIntCast(in); got != want {
			t.Errorf("(int)%q = %d, want %d", in, got, want)
		}
	}
}
