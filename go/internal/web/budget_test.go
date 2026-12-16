package web

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// waitersQueued waits until n requests wait on b.
func waitersQueued(t *testing.T, b *budget, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.mu.Lock()
		got := len(b.waiters)
		b.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d waiters queued, want %d", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// A waiter that gives up at the head of the queue lets the waiters behind
// it that fit the free bytes go at once: they queued only because it was
// first, and no release may ever come to wake them.
func TestBudget_TimedOutHeadGrantsTheWaitersBehind(t *testing.T) {
	b := newBudget(100)
	if got := b.acquire(context.Background(), 60); got != 60 {
		t.Fatalf("took %d", got)
	}

	headCtx, cancelHead := context.WithCancel(context.Background())
	headDone := make(chan any, 1)
	go func() {
		defer func() { headDone <- recover() }()
		b.acquire(headCtx, 100)
	}()
	waitersQueued(t, b, 1)

	granted := make(chan int64, 1)
	go func() { granted <- b.acquire(context.Background(), 30) }()
	waitersQueued(t, b, 2)

	cancelHead()
	if r := <-headDone; r != http.ErrAbortHandler {
		t.Fatalf("the head waiter ended with %v", r)
	}
	select {
	case n := <-granted:
		if n != 30 {
			t.Errorf("the second waiter took %d", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the second waiter still waits though 40 bytes are free")
	}
	if free := b.available(); free != 10 {
		t.Errorf("free %d, want 10", free)
	}
	b.release(90)
	if free := b.available(); free != 100 {
		t.Errorf("free %d after releasing everything", free)
	}
}
