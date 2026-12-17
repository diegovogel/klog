package media

import (
	"context"
	"sync"
)

// keyedMutex is one mutex per key, created on first use and freed when no
// caller holds or waits for it, so the map holds only the keys in use. Each
// key's mutex is a one-slot channel: a waiter selects on it and on its
// context, so a request that ends stops waiting (PHP's cache lock waits
// with a deadline the same way). The zero value is ready to use.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*keyEntry
}

// keyEntry is one key's mutex: holding it is a token in slot. refs counts
// the holder and the waiters.
type keyEntry struct {
	slot chan struct{}
	refs int
}

// lock waits until it holds key's mutex, or until ctx ends (its error is
// then returned and nothing is held). The returned unlock may be called
// more than once.
func (k *keyedMutex) lock(ctx context.Context, key string) (unlock func(), err error) {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyEntry{}
	}
	e := k.m[key]
	if e == nil {
		e = &keyEntry{slot: make(chan struct{}, 1)}
		k.m[key] = e
	}
	e.refs++
	k.mu.Unlock()

	// A context that already ended never takes the mutex, even when it is
	// free: select would otherwise pick at random between the two.
	if err := ctx.Err(); err != nil {
		k.drop(key, e)
		return nil, err
	}
	select {
	case e.slot <- struct{}{}:
	case <-ctx.Done():
		k.drop(key, e)
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			<-e.slot
			k.drop(key, e)
		})
	}, nil
}

// drop gives up one reference to e, freeing the key when it was the last.
func (k *keyedMutex) drop(key string, e *keyEntry) {
	k.mu.Lock()
	defer k.mu.Unlock()
	e.refs--
	if e.refs == 0 {
		delete(k.m, key)
	}
}

// waiting is the number of callers waiting for key's mutex (not counting
// its holder).
func (k *keyedMutex) waiting(key string) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	e := k.m[key]
	if e == nil {
		return 0
	}
	return e.refs - len(e.slot)
}

// size is the number of keys held or waited for.
func (k *keyedMutex) size() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.m)
}
