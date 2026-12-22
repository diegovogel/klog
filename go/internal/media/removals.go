package media

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/config"
)

// Removals removes files and folders under the data folder's media/ and
// chunks/, each under a shared flock on data/locks/file-removals, so that
// `klog backup --media`, which takes that lock exclusively while it copies
// both folders, sees them consistent with its database snapshot
// (architecture 4.6).
//
// A removal never blocks a request: a backup can hold the lock for minutes,
// longer than nginx waits for an upload's answer. Remove therefore tries
// the lock without waiting and, while a backup holds it, queues the name and
// returns at once. Run (one goroutine the app owns) and Drain remove what
// is queued once the lock is free. A queue lost because the process ended
// first (a crash, or a stop while a backup still held the lock) only leaves
// files no row names: the upload cleanup removes an expired session's chunk
// folder, and backups list the rest as extras.
//
// A queued name must not outlive its file: Forget it before writing a new
// file under it.
//
// TryLock and Lock take the shared lock, without waiting and waiting;
// NewRemovals sets them to the flock on the data folder, and tests may
// substitute their own. The zero value with both set is ready to use.
type Removals struct {
	TryLock func() (release func(), ok bool, err error)
	Lock    func(ctx context.Context) (release func(), err error)
	// Logger reports deferred removals and the ones that fail later. Nil
	// discards.
	Logger *slog.Logger

	mu    sync.Mutex
	queue []removal
	wake  chan struct{} // one pending nudge for Run
	busy  chan struct{} // held by whoever is removing queued names

	beforeQueued func(name string) // tests only: runs as a queued removal starts
}

// removal is one queued name in its data root.
type removal struct {
	root *os.Root
	name string
}

// NewRemovals is a Removals over the data folder's
// locks/file-removals flock.
func NewRemovals(data *os.Root, logger *slog.Logger) *Removals {
	return &Removals{
		TryLock: func() (func(), bool, error) { return config.TryFlock(data, config.FileRemovalsLock, true) },
		Lock: func(ctx context.Context) (func(), error) {
			return config.Flock(ctx, data, config.FileRemovalsLock, true, config.LockRetry)
		},
		Logger: logger,
	}
}

// Remove removes name from root now, under the shared lock, or queues it
// when the lock cannot be taken without waiting; it never waits. name is
// relative to the data folder: a file under media/ (removed alone; a
// folder there is an error), or a chunk folder or part under chunks/
// (removed with everything in it). A name already missing is not an
// error. A queued removal returns nil.
func (r *Removals) Remove(root *os.Root, name string) error {
	if err := checkRemovalName(name); err != nil {
		return err
	}
	release, ok, err := r.TryLock()
	if err != nil {
		return fmt.Errorf("media: removing %s: %w", name, err)
	}
	if !ok {
		r.enqueue(root, name)
		return nil
	}
	defer release()
	return removeName(root, name)
}

// Folders are the data folder's folders that Empty empties.
var Folders = []string{"media", "chunks"}

// Empty removes everything under Folders, which stay, for a demo reset. The caller holds the release of Lock, so a
// `klog backup --media` under way has finished before the files go.
func (r *Removals) Empty(root *os.Root) error {
	for _, dir := range Folders {
		entries, err := fs.ReadDir(root.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("media: emptying %s: %w", dir, err)
		}
		for _, e := range entries {
			if err := root.RemoveAll(dir + "/" + e.Name()); err != nil {
				return fmt.Errorf("media: emptying %s: %w", dir, err)
			}
		}
	}
	return nil
}

// Forget drops every queued removal of name: the caller is about to put a
// new file there, which a removal queued for the old one must not take. A
// queued removal that is running is waited for, so none reaches the new
// file once Forget has returned.
func (r *Removals) Forget(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queue = slices.DeleteFunc(r.queue, func(q removal) bool { return q.name == name })
}

// Run removes queued names as they come, until ctx ends. Names still
// queued then stay for Drain. A lock that fails (not ctx ending) is logged
// and tried again after config.LockRetry, so queued names never wait for
// the next deferral to wake Run.
func (r *Removals) Run(ctx context.Context) {
	wake := r.wakeChan()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		for {
			err := r.process(ctx)
			if err == nil || ctx.Err() != nil {
				break
			}
			r.logger().Warn("Deferred file removals could not take the file-removals lock", "error", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(config.LockRetry):
			}
		}
	}
}

// Drain removes every queued name, waiting for the lock until ctx ends:
// at shutdown (architecture 8.3, with a 5 s bound) and at the end of a
// CLI command. It returns nil once nothing is queued, else an error
// naming how many removals are still queued; those are lost when the
// process exits.
func (r *Removals) Drain(ctx context.Context) error {
	if err := r.process(ctx); err != nil {
		if n := len(r.Pending()); n > 0 {
			return fmt.Errorf("media: %d deferred removals not done: %w", n, err)
		}
	}
	return nil
}

// Pending lists the queued names, oldest first.
func (r *Removals) Pending() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, len(r.queue))
	for i, q := range r.queue {
		names[i] = q.name
	}
	return names
}

func (r *Removals) enqueue(root *os.Root, name string) {
	r.mu.Lock()
	r.queue = append(r.queue, removal{root: root, name: name})
	r.mu.Unlock()
	r.logger().Info("A removal waits for the backup that holds the file-removals lock", "name", name)
	select {
	case r.wakeChan() <- struct{}{}:
	default:
	}
}

// process removes queued names until none is left or ctx ends. One caller
// at a time (Run or Drain) removes, holding busy, so Drain returns only
// once a removal Run had started is done too.
func (r *Removals) process(ctx context.Context) error {
	busy := r.busyChan()
	select {
	case busy <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-busy }()
	for {
		r.mu.Lock()
		if len(r.queue) == 0 {
			r.mu.Unlock()
			return nil
		}
		r.mu.Unlock()
		release, err := r.Lock(ctx)
		if err != nil {
			return err
		}
		for {
			name, ok, err := r.removeFirst()
			if !ok {
				break
			}
			if err != nil {
				r.logger().Warn("A deferred removal failed", "name", name, "error", err.Error())
			}
		}
		release()
	}
}

// removeFirst removes the oldest queued name, holding mu while it does, so
// that Forget sees it either still queued or gone. ok is false when nothing
// is queued.
func (r *Removals) removeFirst() (name string, ok bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.queue) == 0 {
		return "", false, nil
	}
	q := r.queue[0]
	r.queue = r.queue[1:]
	if r.beforeQueued != nil {
		r.beforeQueued(q.name)
	}
	return q.name, true, removeName(q.root, q.name)
}

func (r *Removals) wakeChan() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.wake == nil {
		r.wake = make(chan struct{}, 1)
	}
	return r.wake
}

func (r *Removals) busyChan() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.busy == nil {
		r.busy = make(chan struct{}, 1)
	}
	return r.busy
}

func (r *Removals) logger() *slog.Logger {
	if r.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Logger
}

// checkRemovalName refuses a name that is not a clean local path naming
// something inside media/ or chunks/ (never either folder itself, and no
// "." or ".." that could clean to a folder above it).
func checkRemovalName(name string) error {
	if !localPath(name) || path.Clean(name) != name {
		return fmt.Errorf("media: %q is not a path inside the data folder", name)
	}
	for _, prefix := range []string{"media/", "chunks/"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok && rest != "" {
			return nil
		}
	}
	return fmt.Errorf("media: %q is not inside media/ or chunks/", name)
}

// removeName removes a media/ file, or a chunks/ folder or part with
// everything in it. Missing is fine.
func removeName(root *os.Root, name string) error {
	var err error
	if strings.HasPrefix(name, "chunks/") {
		err = root.RemoveAll(name)
	} else {
		err = root.Remove(name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("media: removing %s: %w", name, err)
	}
	return nil
}
