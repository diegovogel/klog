package media

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestKeyedMutex_ExcludesPerKey: one holder per key at a time, keys apart
// from each other, and no entry left once every caller is done.
func TestKeyedMutex_ExcludesPerKey(t *testing.T) {
	var k keyedMutex
	var inside [2]atomic.Int32
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			key := []string{"a", "b"}[i%2]
			unlock, err := k.lock(context.Background(), key)
			if err != nil {
				t.Error(err)
				return
			}
			if n := inside[i%2].Add(1); n != 1 {
				t.Errorf("%d holders of %s", n, key)
			}
			time.Sleep(100 * time.Microsecond)
			inside[i%2].Add(-1)
			unlock()
			unlock() // a second call does nothing
		})
	}
	wg.Wait()
	if n := k.size(); n != 0 {
		t.Errorf("%d keys left", n)
	}
}

// TestKeyedMutex_CancelledWaitersLeaveNoEntries: waiters whose context ends
// stop waiting with its error, and half the waiters giving up leaves no
// entry behind once the rest are done (risk 3).
func TestKeyedMutex_CancelledWaitersLeaveNoEntries(t *testing.T) {
	var k keyedMutex
	unlock, err := k.lock(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var gaveUp, got atomic.Int32
	cancels := make([]context.CancelFunc, 20)
	for i := range 20 {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		wg.Go(func() {
			u, err := k.lock(ctx, "s")
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					t.Errorf("waiter %d: %v", i, err)
				}
				gaveUp.Add(1)
				return
			}
			got.Add(1)
			u()
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for k.waiting("s") != 20 {
		if time.Now().After(deadline) {
			t.Fatalf("%d waiting, want 20", k.waiting("s"))
		}
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 20; i += 2 {
		cancels[i]()
	}
	for k.waiting("s") != 10 {
		if time.Now().After(deadline) {
			t.Fatalf("%d waiting after the cancels, want 10", k.waiting("s"))
		}
		time.Sleep(time.Millisecond)
	}
	unlock()
	wg.Wait()
	for _, c := range cancels {
		c()
	}
	if gaveUp.Load() != 10 || got.Load() != 10 {
		t.Errorf("%d gave up, %d got the lock", gaveUp.Load(), got.Load())
	}
	if n := k.size(); n != 0 || k.waiting("s") != 0 {
		t.Errorf("%d keys left", n)
	}
}

// TestKeyedMutex_EndedContextNeverTakesAFreeLock: a request already gone
// does not take the lock even when nobody holds it.
func TestKeyedMutex_EndedContextNeverTakesAFreeLock(t *testing.T) {
	var k keyedMutex
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 100 {
		if u, err := k.lock(ctx, "s"); err == nil {
			u()
			t.Fatal("an ended context took the lock")
		}
	}
	if k.size() != 0 {
		t.Error("an entry is left")
	}
}
