package auth

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/sanitize"
)

// loginThrottleGolden is throttle_keys.json: the transliteration of each
// code point mb_strtolower can produce, and whole login keys PHP made.
type loginThrottleGolden struct {
	Table   [][3]json.RawMessage `json:"table"`
	Strings []struct {
		Name  string          `json:"name"`
		Email json.RawMessage `json:"email"`
		IP    string          `json:"ip"`
		Key   json.RawMessage `json:"key"`
	} `json:"strings"`
}

func loginReadThrottleGolden(t *testing.T) loginThrottleGolden {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "throttle_keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Data loginThrottleGolden }
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file.Data
}

// loginGoldenStr decodes golden_str: a plain string, or {"b64": ...} for
// bytes that are not UTF-8.
func loginGoldenStr(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var b struct{ B64 string }
	if err := json.Unmarshal(raw, &b); err != nil || b.B64 == "" {
		t.Fatalf("golden string %s", raw)
	}
	out, err := base64.StdEncoding.DecodeString(b.B64)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestThrottleKey_MatchesPHP: every whole key LoginRequest::throttleKey made
// (control characters alone and next to non-ASCII, invisible characters,
// final sigma, U+0130, IPv6) is ThrottleKey's.
func TestThrottleKey_MatchesPHP(t *testing.T) {
	g := loginReadThrottleGolden(t)
	if len(g.Strings) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range g.Strings {
		email, want := loginGoldenStr(t, c.Email), loginGoldenStr(t, c.Key)
		if got := ThrottleKey(email, c.IP); got != want {
			t.Errorf("%s: ThrottleKey(%q, %q) = %q, want %q", c.Name, email, c.IP, got, want)
		}
	}
}

// TestThrottleKey_TableComplete: each code point of the golden table, alone,
// transliterates as PHP did (so translit_table.go is current), every code
// point mb_strtolower can produce is in the table, and every output is ASCII
// (store.cleanLimiterKey refuses anything else).
func TestThrottleKey_TableComplete(t *testing.T) {
	g := loginReadThrottleGolden(t)
	covered := map[rune]bool{}
	var last rune = -1
	for _, row := range g.Table {
		var lo, hi rune
		if err := json.Unmarshal(row[0], &lo); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(row[1], &hi); err != nil {
			t.Fatal(err)
		}
		want := loginGoldenStr(t, row[2])
		if lo <= last || hi < lo {
			t.Fatalf("row [%d, %d] out of order", lo, hi)
		}
		last = hi
		for i := 0; i < len(want); i++ {
			if want[i] >= utf8.RuneSelf {
				t.Fatalf("U+%04X maps to non-ASCII %q", lo, want)
			}
		}
		for r := lo; r <= hi; r++ {
			if r >= 0xD800 && r <= 0xDFFF {
				continue
			}
			covered[r] = true
			if got := transliterate(string(r)); got != want {
				t.Fatalf("U+%04X alone: %q, want %q", r, got, want)
			}
		}
	}
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		for _, l := range sanitize.MBStrToLower(string(r)) {
			if !covered[l] {
				t.Fatalf("mb_strtolower(U+%04X) gives U+%04X, which the table lacks", r, l)
			}
		}
	}
	for _, r := range []rune{'ς', 'σ'} {
		if !covered[r] {
			t.Errorf("the table lacks U+%04X", r)
		}
	}
}

// TestThrottleKey_NotUTF8Dropped: bytes that are not UTF-8 are dropped, as
// voku's clean() drops them, so the key stays ASCII.
func TestThrottleKey_NotUTF8Dropped(t *testing.T) {
	if got := ThrottleKey("a\xffb@example.com", "127.0.0.1"); got != "ab@example.com|127.0.0.1" {
		t.Errorf("got %q", got)
	}
}
