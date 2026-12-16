package testkit

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

func TestNew_FixedClockSeededRandomMigratedStore(t *testing.T) {
	a := New(t, WithDemo(), WithConfig(func(c *config.Config) { c.BcryptCost = 4 }))
	if !a.Clock().Now().Equal(Start) || !a.Config.Demo.Enabled || a.Config.BcryptCost != 4 {
		t.Fatalf("clock %v, demo %v, cost %d", a.Clock().Now(), a.Config.Demo.Enabled, a.Config.BcryptCost)
	}
	a.Clock().Advance(time.Hour)
	if got := a.Clock().Now(); !got.Equal(Start.Add(time.Hour)) {
		t.Fatalf("Advance: %v", got)
	}

	b := New(t)
	x, _ := secret.Token(a.Rand, 16)
	y, _ := secret.Token(b.Rand, 16)
	if x != y {
		t.Fatal("two apps with the default seed draw different values")
	}

	ctx := context.Background()
	if err := a.Store.Write(ctx, func(tx *store.Tx) error {
		return store.PutKV(ctx, tx, "k", "v", time.Time{})
	}); err != nil {
		t.Fatal(err)
	}
	a.Logger.Info("hello", "password", "pw")
	if logs := a.Logs(); logs == "" || strings.Contains(logs, `"pw"`) {
		t.Fatalf("logs %q", logs)
	}
}

// Concurrent draws from the app's random source must not race, as they do
// not with crypto/rand.Reader in production, and must never hand two seals
// the same nonce.
func TestNew_RandomSafeForConcurrentUse(t *testing.T) {
	a := New(t)
	const workers, each = 4, 100
	var mu sync.Mutex
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				s, err := a.Box.Seal([]byte("x"), "c")
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen[s] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != workers*each {
		t.Fatalf("%d distinct seals of %d: a nonce was reused", len(seen), workers*each)
	}
}
