package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// coreSpendHasher records what the Service asks of bcrypt.
type coreSpendHasher struct{ calls []string }

func (h *coreSpendHasher) Hash(pw []byte, cost int) (string, error) {
	h.calls = append(h.calls, fmt.Sprintf("hash %s at %d", pw, cost))
	return "", nil
}

func (h *coreSpendHasher) Compare(hash string, pw []byte) bool {
	h.calls = append(h.calls, fmt.Sprintf("compare %s against %s", pw, hash))
	return false
}

// TestPassword_SpendOneHashFollowsTheCost: an unknown email costs one
// comparison against DummyHash at cost 12, and one hash of the fixed value
// at any other cost (TimingSafeUserProvider::spendOneHash).
func TestPassword_SpendOneHashFollowsTheCost(t *testing.T) {
	for cost, want := range map[int][]string{
		12: {"compare submitted against " + DummyHash},
		10: {"hash timing-safe-dummy-password at 10"},
		4:  {"hash timing-safe-dummy-password at 4"},
	} {
		h := &coreSpendHasher{}
		s := New(Options{Now: time.Now, Rand: bytes.NewReader(nil), Cost: cost, Hasher: h})
		s.spendOneHash(context.Background(), "submitted")
		if !slices.Equal(h.calls, want) {
			t.Errorf("cost %d: calls %v, want %v", cost, h.calls, want)
		}
	}
}

// TestPassword_HashedCastMatchesPHP: castHashed keeps, hashes or refuses
// each value as the users model's 'hashed' cast does at cost 12
// (bcrypt.json "hashed_cast"): only what PHP 8.5's password_get_info calls
// bcrypt is kept, never a password that merely starts "$2y".
func TestPassword_HashedCastMatchesPHP(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "bcrypt.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Data struct {
			HashedCast []struct {
				Value   string          `json:"value"`
				Outcome json.RawMessage `json:"outcome"`
			} `json:"hashed_cast"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Data.HashedCast) == 0 {
		t.Fatal("bcrypt.json has no hashed_cast cases")
	}
	for _, c := range file.Data.HashedCast {
		var kind string
		var refused struct {
			Error struct{ Class, Message string } `json:"error"`
		}
		if json.Unmarshal(c.Outcome, &kind) != nil {
			if err := json.Unmarshal(c.Outcome, &refused); err != nil || refused.Error.Class != "RuntimeException" {
				t.Fatalf("%q: unexpected outcome %s", c.Value, c.Outcome)
			}
			kind = "refused"
		}
		h := &coreSpendHasher{}
		s := New(Options{Now: time.Now, Rand: bytes.NewReader(nil), Cost: 12, Hasher: h})
		got, err := s.castHashed(context.Background(), c.Value)
		switch kind {
		case "kept":
			if err != nil || got != c.Value || len(h.calls) != 0 {
				t.Errorf("%q: castHashed = %q, %v, calls %v; PHP keeps it", c.Value, got, err, h.calls)
			}
		case "hashed":
			if err != nil || !slices.Equal(h.calls, []string{fmt.Sprintf("hash %s at 12", c.Value)}) {
				t.Errorf("%q: castHashed = %q, %v, calls %v; PHP hashes it", c.Value, got, err, h.calls)
			}
		case "refused":
			if !errors.Is(err, ErrHashConfig) || err.Error() != refused.Error.Message || len(h.calls) != 0 {
				t.Errorf("%q: castHashed = %q, %v; PHP refuses it with %q", c.Value, got, err, refused.Error.Message)
			}
		default:
			t.Fatalf("%q: unknown outcome %q", c.Value, kind)
		}
	}
}

// TestPassword_EndedRequestGivesUpItsBcryptSlot: a request whose context
// ends while every bcrypt slot is taken stops waiting: the hash returns the
// context's error and the compare says no, without running bcrypt.
func TestPassword_EndedRequestGivesUpItsBcryptSlot(t *testing.T) {
	h := &coreSpendHasher{}
	s := New(Options{Now: time.Now, Rand: bytes.NewReader(nil), Cost: 4, Hasher: h, BcryptSlots: 1})
	s.slots <- struct{}{} // every slot busy
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		hashErr error
		match   bool
	}
	done := make(chan result, 1)
	go func() {
		_, err := s.HashPassword(ctx, "pw")
		done <- result{err, s.CheckPassword(ctx, store.User{Password: DummyHash}, "pw")}
	}()
	cancel()
	select {
	case r := <-done:
		if !errors.Is(r.hashErr, context.Canceled) || r.match || len(h.calls) != 0 {
			t.Errorf("hash error %v, match %v, bcrypt calls %v", r.hashErr, r.match, h.calls)
		}
	case <-time.After(2 * time.Second):
		<-s.slots
		t.Fatal("a cancelled request still waits for a bcrypt slot")
	}
}
