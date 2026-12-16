package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func attempt(t *testing.T, db *store.DB, key string, max int, decay time.Duration, now time.Time) store.Decision {
	t.Helper()
	var d store.Decision
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		d, err = store.Attempt(ctx, tx, key, max, decay, now)
		return err
	})
	return d
}

// TestLimiter_AttemptWindow follows ThrottleRequests: max hits pass with
// the remaining count going down, the next is blocked with the time left in
// the window, a blocked attempt is not counted, and the window resets when
// it ends.
func TestLimiter_AttemptWindow(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	t0 := storetest.Now
	for i := 1; i <= 3; i++ {
		d := attempt(t, db, "k", 3, time.Minute, t0.Add(time.Duration(i-1)*time.Second))
		if !d.Allowed || d.Remaining != 3-i || d.RetryAfter != time.Duration(61-i)*time.Second {
			t.Fatalf("hit %d: %+v", i, d)
		}
	}
	d := attempt(t, db, "k", 3, time.Minute, t0.Add(10*time.Second))
	if d.Allowed || d.Remaining != 0 || d.RetryAfter != 50*time.Second {
		t.Fatalf("blocked: %+v", d)
	}
	if n, ok, _ := store.GetKV(context.Background(), db.Read(), "k", t0.Add(10*time.Second)); !ok || n != "3" {
		t.Fatalf("a blocked attempt was counted: %q", n)
	}
	// The window opened at t0 and ends at t0+60s: still blocked a second
	// before, open at the end (the cache's expiration <= now).
	if d := attempt(t, db, "k", 3, time.Minute, t0.Add(59*time.Second)); d.Allowed || d.RetryAfter != time.Second {
		t.Fatalf("one second before the end: %+v", d)
	}
	if d := attempt(t, db, "k", 3, time.Minute, t0.Add(60*time.Second)); !d.Allowed || d.Remaining != 2 || d.RetryAfter != time.Minute {
		t.Fatalf("new window: %+v", d)
	}
}

func TestLimiter_TooManyAttemptsHitAndClear(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	now := storetest.Now
	decay := 10 * time.Minute
	tooMany := func(at time.Time) (bool, time.Duration) {
		t.Helper()
		b, d, err := store.TooManyAttempts(ctx, db.Read(), "two_factor_challenge:1", 2, at)
		if err != nil {
			t.Fatal(err)
		}
		return b, d
	}
	if b, _ := tooMany(now); b {
		t.Fatal("blocked before any hit")
	}
	for want := 1; want <= 2; want++ {
		var hits int
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
			hits, err = store.Hit(ctx, tx, "two_factor_challenge:1", decay, now)
			return err
		})
		if hits != want {
			t.Fatalf("Hit = %d, want %d", hits, want)
		}
	}
	if b, d := tooMany(now.Add(time.Minute)); !b || d != 9*time.Minute {
		t.Fatalf("after two hits: %v %v", b, d)
	}
	if b, _ := tooMany(now.Add(decay)); b {
		t.Fatal("still blocked after the window")
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.ClearAttempts(ctx, tx, "two_factor_challenge:1")
	})
	if b, _ := tooMany(now); b {
		t.Fatal("blocked after ClearAttempts")
	}
	for _, k := range []string{"two_factor_challenge:1", "two_factor_challenge:1:timer"} {
		if _, ok, _ := store.GetKV(ctx, db.Read(), k, now); ok {
			t.Errorf("%s survived ClearAttempts", k)
		}
	}
}

// TestLimiter_KeysAreCleaned: RateLimiter::cleanRateLimiterKey runs
// htmlentities and keeps the first letter of each named entity, so the
// first two keys share one counter in PHP and must here (values checked
// with PHP 8.5).
func TestLimiter_KeysAreCleaned(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	now := storetest.Now
	attempt(t, db, `x&y<z>w"v`, 5, time.Minute, now)
	if d := attempt(t, db, "xaylzgwqv", 5, time.Minute, now); d.Remaining != 3 {
		t.Fatalf("remaining %d: the keys do not share a counter", d.Remaining)
	}
	for key, want := range map[string]string{"it's": "it&#039;s", "a&amp;b": "aaamp;b"} {
		attempt(t, db, key, 5, time.Minute, now)
		if v, ok, _ := store.GetKV(ctx, db.Read(), want, now); !ok || v != "1" {
			t.Errorf("%q: cleaned key %q holds %q, %v", key, want, v, ok)
		}
	}
	if err := db.Write(ctx, func(tx *store.Tx) error {
		_, err := store.Attempt(ctx, tx, "caf\u00e9|::1", 5, time.Minute, now)
		return err
	}); err == nil {
		t.Fatal("a non-ASCII key was accepted")
	}
}
