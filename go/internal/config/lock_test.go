package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func lockRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

// TestFlock_ExclusiveWaitsForShared: shared locks sit beside each other;
// an exclusive one is refused without waiting while a shared one is held,
// waits for it with Flock and gets it once it is let go, and then keeps a
// shared one out. The file and its folder are created 0600 and 0700.
func TestFlock_ExclusiveWaitsForShared(t *testing.T) {
	root, dir := lockRoot(t)
	rel1, ok, err := TryFlock(root, FileRemovalsLock, true)
	if err != nil || !ok {
		t.Fatalf("first shared lock: ok %v, %v", ok, err)
	}
	rel2, ok, err := TryFlock(root, FileRemovalsLock, true)
	if err != nil || !ok {
		t.Fatalf("second shared lock beside the first: ok %v, %v", ok, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "locks")); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("locks/: %v, %v", fi, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, FileRemovalsLock)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%s: %v, %v", FileRemovalsLock, fi, err)
	}
	if _, ok, err := TryFlock(root, FileRemovalsLock, false); err != nil || ok {
		t.Fatalf("exclusive lock while shared ones are held: ok %v, %v", ok, err)
	}

	got := make(chan func(), 1)
	errs := make(chan error, 1)
	go func() {
		release, err := Flock(context.Background(), root, FileRemovalsLock, false, 10*time.Millisecond)
		if err != nil {
			errs <- err
			return
		}
		got <- release
	}()
	rel1()
	select {
	case <-got:
		t.Fatal("the exclusive lock was taken while a shared one was still held")
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(100 * time.Millisecond):
	}
	rel2()
	var release func()
	select {
	case release = <-got:
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("the exclusive lock was not taken once the shared ones were let go")
	}
	if _, ok, err := TryFlock(root, FileRemovalsLock, true); err != nil || ok {
		t.Errorf("shared lock while the exclusive one is held: ok %v, %v", ok, err)
	}
	release()
	rel, ok, err := TryFlock(root, FileRemovalsLock, true)
	if err != nil || !ok {
		t.Fatalf("shared lock after the exclusive one: ok %v, %v", ok, err)
	}
	rel()
}

// TestFlock_GivesUpWhenTheContextEnds: a wait for a held lock ends with
// the context's error, and the lock it waited for is untouched.
func TestFlock_GivesUpWhenTheContextEnds(t *testing.T) {
	root, _ := lockRoot(t)
	held, ok, err := TryFlock(root, HeavyLock, false)
	if err != nil || !ok {
		t.Fatalf("ok %v, %v", ok, err)
	}
	defer held()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	release, err := Flock(ctx, root, HeavyLock, false, 10*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || release != nil {
		t.Fatalf("Flock: %v, release %v; want the deadline", err, release != nil)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Flock took %v to give up", d)
	}
}

// TestFlock_OpenErrorsAreErrors: a lock whose file cannot be opened is an
// error, not a lock another holds.
func TestFlock_OpenErrorsAreErrors(t *testing.T) {
	root, _ := lockRoot(t)
	if err := root.WriteFile("locks", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := TryFlock(root, FileRemovalsLock, true); err == nil || ok {
		t.Errorf("TryFlock under a file: ok %v, %v", ok, err)
	}
	if _, err := Flock(context.Background(), root, FileRemovalsLock, true, time.Millisecond); err == nil {
		t.Error("Flock under a file: no error")
	}
	if err := root.Mkdir("dir.lock", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := TryFlock(root, "dir.lock", false); err == nil || ok {
		t.Errorf("TryFlock on a folder: ok %v, %v", ok, err)
	}
}

// TestTryFlock_ConcurrentFirstUse: several goroutines may take a lock whose
// file does not exist yet (macOS's openat through os.Root then answers some
// of them that there is no such file).
func TestTryFlock_ConcurrentFirstUse(t *testing.T) {
	for range 200 {
		root, _ := lockRoot(t)
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			wg.Go(func() {
				release, ok, err := TryFlock(root, FileRemovalsLock, true)
				switch {
				case err != nil:
					errs <- err
				case !ok:
					errs <- errors.New("a shared lock was refused beside another")
				default:
					release()
				}
			})
		}
		wg.Wait()
		close(errs)
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		root.Close()
	}
}
