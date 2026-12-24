package media

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
)

// syncBuf is a log sink safe for the removal goroutine.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// removalsRoot is a data root with media/a.jpg, media/b.jpg and a chunk
// folder chunks/u1/ holding two parts.
func removalsRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	root, dir := dataRoot(t)
	for _, d := range []string{"media/uploads", "chunks/u1"} {
		if err := root.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"media/uploads/a.jpg", "media/uploads/b.jpg", "chunks/u1/0.part", "chunks/u1/1.part"} {
		if err := root.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, dir
}

func there(t *testing.T, root *os.Root, name string) bool {
	t.Helper()
	_, err := root.Lstat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// waitGone waits up to 5 s for name to be removed.
func waitGone(t *testing.T, root *os.Root, name string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if !there(t, root, name) {
			return
		}
	}
	t.Fatalf("%s is still there", name)
}

// holdBackup takes the removal lock exclusively, as `klog backup --media`
// does, and returns its release.
func holdBackup(t *testing.T, root *os.Root) func() {
	t.Helper()
	release, ok, err := config.TryFlock(root, config.FileRemovalsLock, false)
	if err != nil || !ok {
		t.Fatalf("exclusive removal lock: ok %v, %v", ok, err)
	}
	var once sync.Once
	t.Cleanup(func() { once.Do(release) })
	return func() { once.Do(release) }
}

// TestRemovals_Remove: a media/ file goes, a chunk folder goes with its
// parts, a name already missing is not an error, and a name outside
// media/ and chunks/, or one that could clean to a folder above them, is
// refused without touching anything.
func TestRemovals_Remove(t *testing.T) {
	root, dir := removalsRoot(t)
	r := NewRemovals(root, nil)
	for _, name := range []string{"media/uploads/a.jpg", "chunks/u1", "media/uploads/a.jpg", "chunks/u1", "chunks/none/0.part"} {
		if err := r.Remove(root, name); err != nil {
			t.Fatalf("Remove(%q): %v", name, err)
		}
		if there(t, root, name) {
			t.Errorf("%s is still there", name)
		}
	}
	if err := root.WriteFile("tmp/keep", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"", "media", "media/", "chunks", "chunks/", "media/..", "media/../tmp/keep", "chunks/../tmp",
		"media/./uploads/b.jpg", "media//uploads/b.jpg", "../tmp/keep", "tmp/keep", "tmp",
		filepath.Join(dir, "media", "uploads", "b.jpg"), `media\..\tmp\keep`, "media/uploads/b.jpg\x00",
	} {
		if err := r.Remove(root, name); err == nil {
			t.Errorf("Remove(%q): want an error", name)
		}
	}
	for _, name := range []string{"tmp/keep", "media/uploads/b.jpg", "media/uploads"} {
		if !there(t, root, name) {
			t.Errorf("a refused removal deleted %s", name)
		}
	}
	// A media/ name is one file: a folder there is an error, not removed
	// with what is in it.
	if err := r.Remove(root, "media/uploads"); err == nil || !there(t, root, "media/uploads/b.jpg") {
		t.Errorf("Remove of a media folder: %v", err)
	}
}

// TestRemovals_SharedBesideShared: removals take the lock shared, so one
// held by another removal (another process) does not delay them.
func TestRemovals_SharedBesideShared(t *testing.T) {
	root, _ := removalsRoot(t)
	other, ok, err := config.TryFlock(root, config.FileRemovalsLock, true)
	if err != nil || !ok {
		t.Fatalf("ok %v, %v", ok, err)
	}
	defer other()
	r := NewRemovals(root, nil)
	if err := r.Remove(root, "media/uploads/a.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(root, "chunks/u1"); err != nil {
		t.Fatal(err)
	}
	if there(t, root, "media/uploads/a.jpg") || there(t, root, "chunks/u1") {
		t.Error("a removal beside another shared holder did not happen")
	}
	if p := r.Pending(); len(p) != 0 {
		t.Errorf("queued %v", p)
	}
}

// TestRemovals_DeferredWhileBackupHolds: while a backup holds the lock,
// Remove returns at once and leaves the file; Run removes it as soon as
// the backup lets go.
func TestRemovals_DeferredWhileBackupHolds(t *testing.T) {
	root, _ := removalsRoot(t)
	logs := &syncBuf{}
	r := NewRemovals(root, slog.New(slog.NewJSONHandler(logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		r.Run(ctx)
	}()
	defer func() {
		cancel()
		<-ran
	}()
	release := holdBackup(t, root)

	start := time.Now()
	for _, name := range []string{"media/uploads/a.jpg", "chunks/u1"} {
		if err := r.Remove(root, name); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Remove waited %v while the backup held the lock", d)
	}
	if !there(t, root, "media/uploads/a.jpg") || !there(t, root, "chunks/u1/0.part") {
		t.Fatal("a file went while the backup held the lock")
	}
	if p := r.Pending(); !slices.Equal(p, []string{"media/uploads/a.jpg", "chunks/u1"}) {
		t.Errorf("Pending %v", p)
	}
	if !strings.Contains(logs.String(), "waits for the backup") {
		t.Errorf("no log line for the deferral: %s", logs.String())
	}

	release()
	waitGone(t, root, "media/uploads/a.jpg")
	waitGone(t, root, "chunks/u1")
	for deadline := time.Now().Add(5 * time.Second); len(r.Pending()) != 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if p := r.Pending(); len(p) != 0 {
		t.Errorf("still queued %v", p)
	}
}

// TestRemovals_DrainedAtShutdown: Drain removes what a backup deferred
// once the lock is free; with the lock still held when its deadline ends
// it reports how many are left, and those stay queued. A failing deferred
// removal is logged, not retried forever.
func TestRemovals_DrainedAtShutdown(t *testing.T) {
	root, _ := removalsRoot(t)
	logs := &syncBuf{}
	r := NewRemovals(root, slog.New(slog.NewJSONHandler(logs, nil)))
	if err := r.Drain(context.Background()); err != nil {
		t.Fatalf("Drain with nothing queued: %v", err)
	}
	release := holdBackup(t, root)
	if err := root.WriteFile("media/uploads/c.jpg", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.MkdirAll("media/folder/inner", 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"media/uploads/a.jpg", "chunks/u1", "media/folder"} {
		if err := r.Remove(root, name); err != nil {
			t.Fatal(err)
		}
	}

	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := r.Drain(short)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "3 deferred removals") {
		t.Fatalf("Drain with the lock held: %v", err)
	}
	if len(r.Pending()) != 3 || !there(t, root, "media/uploads/a.jpg") {
		t.Fatalf("Pending %v after a Drain that could not run", r.Pending())
	}

	drained := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		drained <- r.Drain(ctx)
	}()
	time.Sleep(20 * time.Millisecond)
	release()
	if err := <-drained; err != nil {
		t.Fatalf("Drain once the lock is free: %v", err)
	}
	if there(t, root, "media/uploads/a.jpg") || there(t, root, "chunks/u1") {
		t.Error("Drain left a file")
	}
	if len(r.Pending()) != 0 || !there(t, root, "media/folder/inner") {
		t.Errorf("Pending %v; the failing removal must be dropped and logged", r.Pending())
	}
	if !strings.Contains(logs.String(), "A deferred removal failed") {
		t.Errorf("no log line for the failed removal: %s", logs.String())
	}
}

// TestRemovals_DrainWaitsForRun: a Drain beside Run returns only once the
// removal Run had started is done.
func TestRemovals_DrainWaitsForRun(t *testing.T) {
	root, _ := removalsRoot(t)
	locked := make(chan struct{})
	unlock := make(chan struct{})
	r := &Removals{
		TryLock: func() (func(), bool, error) { return nil, false, nil },
		Lock: func(ctx context.Context) (func(), error) {
			close(locked)
			<-unlock
			return func() {}, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx)
	if err := r.Remove(root, "media/uploads/a.jpg"); err != nil {
		t.Fatal(err)
	}
	<-locked
	drained := make(chan error, 1)
	go func() { drained <- r.Drain(context.Background()) }()
	select {
	case err := <-drained:
		t.Fatalf("Drain returned while Run was removing: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(unlock)
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	if there(t, root, "media/uploads/a.jpg") {
		t.Error("the file is still there after Drain")
	}
}

// Forget waits for a queued removal of the name that has already started,
// so that removal cannot take the file the caller writes next.
func TestRemovals_ForgetWaitsForARunningRemoval(t *testing.T) {
	root, _ := removalsRoot(t)
	const name = "media/uploads/a.jpg"
	r := NewRemovals(root, nil)
	started, proceed := make(chan struct{}), make(chan struct{})
	r.beforeQueued = func(string) {
		close(started)
		<-proceed
	}
	release := holdBackup(t, root)
	if err := r.Remove(root, name); err != nil {
		t.Fatal(err)
	}
	release()
	drained := make(chan error, 1)
	go func() { drained <- r.Drain(context.Background()) }()
	<-started

	forgotten := make(chan struct{})
	go func() {
		r.Forget(name)
		close(forgotten)
	}()
	select {
	case <-forgotten:
		t.Error("Forget returned while the removal was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(proceed)
	<-forgotten
	if there(t, root, name) {
		t.Error("the removal was not done when Forget returned")
	}
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
}

// TestRemovals_LockErrors: a lock that fails is the caller's error, and
// nothing is queued.
func TestRemovals_LockErrors(t *testing.T) {
	root, _ := removalsRoot(t)
	boom := errors.New("boom")
	r := &Removals{
		TryLock: func() (func(), bool, error) { return nil, false, boom },
		Lock:    func(context.Context) (func(), error) { return nil, boom },
	}
	if err := r.Remove(root, "media/uploads/a.jpg"); !errors.Is(err, boom) {
		t.Errorf("Remove: %v", err)
	}
	if !there(t, root, "media/uploads/a.jpg") || len(r.Pending()) != 0 {
		t.Errorf("file gone or queued: %v", r.Pending())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Drain(ctx); err != nil {
		t.Errorf("Drain with nothing queued and a done context: %v", err)
	}
}

// TestRemovals_RunRetriesALockError: a lock error in Run (not its context
// ending) is logged and retried after config.LockRetry, so queued names do
// not wait for the next deferral to wake Run.
func TestRemovals_RunRetriesALockError(t *testing.T) {
	root, _ := removalsRoot(t)
	var logs syncBuf
	var mu sync.Mutex
	calls := 0
	r := &Removals{
		TryLock: func() (func(), bool, error) { return nil, false, nil },
		Lock: func(context.Context) (func(), error) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls == 1 {
				return nil, errors.New("too many open files")
			}
			return func() {}, nil
		},
		Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	if err := r.Remove(root, "media/uploads/a.jpg"); err != nil {
		t.Fatal(err)
	}
	waitGone(t, root, "media/uploads/a.jpg")
	cancel()
	<-done
	if !strings.Contains(logs.String(), "too many open files") || !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the lock error was not logged: %s", logs.String())
	}
}

func TestRemovals_EmptyKeepsOnlyTheTwoFolders(t *testing.T) {
	root, dir := removalsRoot(t)
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"media/uploads/2026/01/a.jpg", "media/sample.jpg", "media/.hidden", "chunks/u/0.part"} {
		if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "media", "link")); err != nil {
		t.Fatal(err)
	}
	if err := NewRemovals(root, nil).Empty(root); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"media", "chunks"} {
		entries, err := os.ReadDir(filepath.Join(dir, folder))
		if err != nil || len(entries) != 0 {
			t.Errorf("%s: %v, %v", folder, entries, err)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("a link's target went: %v", err)
	}
}

// The flock: Remove and the deferred removals each let go of it, and waiting
// for it takes it shared, beside an upload's own removal.
func TestRemovals_TheLockIsSharedAndLetGo(t *testing.T) {
	root, _ := removalsRoot(t)
	r := NewRemovals(root, nil)
	if err := r.Remove(root, "media/uploads/a.jpg"); err != nil {
		t.Fatal(err)
	}
	backup := holdBackup(t, root) // fails while Remove holds on to the lock
	if err := r.Remove(root, "media/uploads/b.jpg"); err != nil {
		t.Fatal(err)
	}
	backup()
	if err := r.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	holdBackup(t, root)() // nor has Drain

	other, ok, err := config.TryFlock(root, config.FileRemovalsLock, true)
	if err != nil || !ok {
		t.Fatalf("shared removal lock: ok %v, %v", ok, err)
	}
	defer other()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	release, err := r.Lock(ctx)
	if err != nil {
		t.Fatalf("Lock beside another shared holder: %v", err)
	}
	release()
}

// Drain with its time up, while another removal is under way: an error that
// counts what is left, and none when nothing is.
func TestRemovals_DrainOutOfTime(t *testing.T) {
	root, _ := removalsRoot(t)
	r := &Removals{TryLock: func() (func(), bool, error) { return nil, false, nil }}
	r.busyChan() <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Drain(ctx); err != nil {
		t.Errorf("nothing queued: %v", err)
	}
	if err := r.Remove(root, "media/uploads/a.jpg"); err != nil {
		t.Fatal(err)
	}
	if err := r.Drain(ctx); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "1 deferred") {
		t.Errorf("one queued: %v", err)
	}
}

// A folder that cannot be read, or a file in it that cannot be removed, fails
// Empty: a demo reset must not go on over what it left.
func TestRemovals_EmptyReportsWhatItLeft(t *testing.T) {
	root, _ := removalsRoot(t)
	if err := root.RemoveAll("media"); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("media", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewRemovals(root, nil).Empty(root); err == nil {
		t.Error("a folder that cannot be read: no error")
	}

	if os.Geteuid() == 0 {
		t.Skip("root removes from a folder it may not write")
	}
	root, dir := removalsRoot(t)
	locked := filepath.Join(dir, "media", "uploads")
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	if err := NewRemovals(root, nil).Empty(root); err == nil {
		t.Error("a file that cannot be removed: no error")
	}
}
