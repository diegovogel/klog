package auth

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNew_Defaults(t *testing.T) {
	s := New(Options{Now: time.Now, Rand: bytes.NewReader(nil)})
	o := s.o
	if cap(s.slots) != 2 || o.CodeTTL != 10*time.Minute || o.ChallengeDecay != 10*time.Minute ||
		o.ChallengeMax != 5 || o.RecoveryCount != 8 || o.Logger == nil || o.Sleep == nil || o.Hasher == nil {
		t.Errorf("%d bcrypt slots, code %v, challenge %d in %v, %d codes",
			cap(s.slots), o.CodeTTL, o.ChallengeMax, o.ChallengeDecay, o.RecoveryCount)
	}
	if one := New(Options{Now: time.Now, Rand: bytes.NewReader(nil), BcryptSlots: 1}); cap(one.slots) != 1 {
		t.Errorf("asked for one bcrypt slot, got %d", cap(one.slots))
	}
	for name, o := range map[string]Options{"no clock": {Rand: bytes.NewReader(nil)}, "no random source": {Now: time.Now}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			New(o)
		}()
	}
}

// A slot won as the request ends is given back, and the request still hears
// that it ended. Which of the two the select takes is chance, so ask often.
func TestAcquire_AnEndedRequestNeverKeepsASlot(t *testing.T) {
	s := New(Options{Now: time.Now, Rand: bytes.NewReader(nil), BcryptSlots: 1})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 200 {
		if err := s.acquire(ctx); err == nil || len(s.slots) != 0 {
			t.Fatalf("try %d: %v, %d slots taken", i, err, len(s.slots))
		}
	}
}

func TestPassword_Edges(t *testing.T) {
	if h, err := (Bcrypt{}).Hash([]byte("password"), 32); err == nil || h != "" {
		t.Errorf("a cost bcrypt does not have: %q, %v", h, err)
	}
	rest := "$" + strings.Repeat("x", 53)
	for hash, want := range map[string]int{
		"$2y$04" + rest: 4, "$2y$09" + rest: 9, "$2y$19" + rest: 19, "$2y$31" + rest: 31,
		// ":" and "/" are the neighbours of the digits.
		"$2y$1:" + rest: 0, "$2y$1/" + rest: 0, "$2y$:0" + rest: 0, "$2y$03" + rest: 0, "$2y$32" + rest: 0,
	} {
		cost, ok := phpBcryptInfo(hash)
		if cost != want && ok || ok != (want != 0) {
			t.Errorf("%s: cost %d, %v", hash[:6], cost, ok)
		}
	}
}

func TestTOTP_Edges(t *testing.T) {
	if _, err := decodeTOTPSecret(strings.Repeat("A", 15)); err == nil {
		t.Error("15 characters taken")
	}
	if _, err := decodeTOTPSecret(strings.Repeat("A", 16)); err != nil {
		t.Errorf("16 characters: %v", err)
	}
	if got := rawURLEncode("AZaz09-_.~ @/:"); got != "AZaz09-_.~%20%40%2F%3A" {
		t.Errorf("rawURLEncode: %s", got)
	}
}

func TestTransliterate_Edges(t *testing.T) {
	// The é sends each string down the long way: a space and a tilde stay,
	// DEL and other control bytes go, a byte that is not UTF-8 goes.
	for in, want := range map[string]string{
		"é ~\x7f\x01\x1fa": "e ~a",
		"é\xffa":           "ea",
		"é\U0010FFFD":      "e?",
	} {
		if got := transliterate(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// What voku calls ASCII comes back as it is, U+0010 included, which the
	// long way drops.
	if got := transliterate("\x10 ~"); got != "\x10 ~" {
		t.Errorf("a space and a tilde beside U+0010: %q", got)
	}
	// A real U+FFFD is a rune like another, not a bad byte.
	if got, want := transliterate(string(utf8.RuneError)), translitRune(utf8.RuneError); got != want {
		t.Errorf("U+FFFD: %q, want %q", got, want)
	}
	// A code point between two runs of the table is unknown, not the next
	// run's text.
	for r := rune(0x80); ; r++ {
		covered := false
		for _, run := range translitTable {
			covered = covered || run.lo <= r && r <= run.hi
		}
		if !covered {
			if got := translitRune(r); got != "?" {
				t.Errorf("U+%04X: %q", r, got)
			}
			break
		}
	}
}
