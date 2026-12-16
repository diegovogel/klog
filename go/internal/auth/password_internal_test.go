package auth

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"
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

func (h *coreSpendHasher) Cost(string) (int, bool) { return 0, false }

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
		s.spendOneHash("submitted")
		if !slices.Equal(h.calls, want) {
			t.Errorf("cost %d: calls %v, want %v", cost, h.calls, want)
		}
	}
}
