package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// LockName is the file in the data folder that serve holds an exclusive
// flock on for its lifetime, and import-laravel for the whole import
// (architecture 8.1, 9.2, 12): a second server started on the same folder
// (an overlapping restart) refuses before it migrates the database or
// sweeps the running server's spool, and neither a server nor an import
// starts on a folder the other is writing. The empty file stays after the
// lock is released; it never makes a folder count as used.
const LockName = "klog.lock"

// ErrDataDirInUse is LockDataDir's error when another process holds the
// lock.
var ErrDataDirInUse = errors.New("another klog process (a server, or an import into it) is using this data folder")

// LockDataDir takes the data folder's exclusive lock without waiting. The
// lock belongs to the open file: closing it releases the lock, as does the
// process ending.
func LockDataDir(root *os.Root, dir string) (*os.File, error) {
	f, err := root.OpenFile(LockName, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", filepath.Join(dir, LockName), err)
	}
	if err = FlockNB(f, syscall.LOCK_EX); err == nil {
		return f, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("%w (it holds %s); stop it first", ErrDataDirInUse, filepath.Join(dir, LockName))
	}
	return nil, fmt.Errorf("locking %s: %w", filepath.Join(dir, LockName), err)
}

// MaintenanceMarker is the file in the data folder that turns maintenance
// mode on (architecture 8.4): `klog maintenance` and the demo reset write it,
// and web looks for it on every request.
const MaintenanceMarker = "maintenance"

// InMaintenance reports whether maintenance mode is on in the data folder
// data.
func InMaintenance(data *os.Root) bool {
	_, err := data.Stat(MaintenanceMarker)
	return err == nil
}

// SetMaintenance turns maintenance mode on or off in the data folder data.
// Turning it on keeps what a marker already holds.
func SetMaintenance(data *os.Root, on bool) error {
	if !on {
		if err := data.Remove(MaintenanceMarker); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	f, err := data.OpenFile(MaintenanceMarker, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// Locks in the data folder besides LockName (architecture 4.6, 9.2).
const (
	// FileRemovalsLock is held shared by every removal of a file or folder
	// under data/media/ or data/chunks/, in the server and in every CLI
	// process, and exclusively by `klog backup --media` while it copies
	// them.
	FileRemovalsLock = "locks/file-removals"
	// HeavyLock is held exclusively around each ffmpeg, libheif or
	// Chromium run, by the server and by CLI commands.
	HeavyLock = "heavy.lock"
	// ScreenshotsLock is held exclusively by a screenshot run, from choosing
	// its clippings to storing the last picture.
	ScreenshotsLock = "locks/screenshots"
	// LockRetry is how often Flock tries again while another holds a
	// conflicting lock.
	LockRetry = 250 * time.Millisecond
)

// TryFlock takes a flock on name in root without waiting: shared, or
// exclusive. The file is created 0600 (its folders 0700) when missing and
// stays after the release. ok is false, with no error, when another open
// file holds a conflicting lock; a lock is per open file, so that is so
// within one process too. release closes the file, which lets the lock go.
func TryFlock(root *os.Root, name string, shared bool) (release func(), ok bool, err error) {
	f, err := openLockFile(root, name)
	if err != nil {
		return nil, false, err
	}
	how := syscall.LOCK_EX
	if shared {
		how = syscall.LOCK_SH
	}
	if err := FlockNB(f, how); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("locking %s: %w", name, err)
	}
	return func() { _ = f.Close() }, true, nil
}

// Flock is TryFlock that waits: while another holds a conflicting lock it
// tries again every retry until it gets the lock or ctx ends, so a caller
// can always give up (a blocking flock cannot be cancelled).
func Flock(ctx context.Context, root *os.Root, name string, shared bool, retry time.Duration) (release func(), err error) {
	var t *time.Ticker
	for {
		rel, ok, tryErr := TryFlock(root, name, shared)
		if tryErr != nil || ok {
			return rel, tryErr
		}
		if t == nil {
			t = time.NewTicker(retry)
			defer t.Stop()
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for %s: %w", name, ctx.Err())
		case <-t.C:
		}
	}
}

func openLockFile(root *os.Root, name string) (*os.File, error) {
	if dir := filepath.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("creating the folder of %s: %w", name, err)
		}
	}
	// When several open a file that does not exist yet, macOS answers some of
	// them, through os.Root's openat, that there is no such file: try again.
	var f *os.File
	var err error
	for range 10 {
		if f, err = root.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600); !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", name, err)
	}
	return f, nil
}

// FlockNB is a non-blocking flock of f that retries an interrupted call:
// syscall.EWOULDBLOCK when another open file holds a conflicting lock.
func FlockNB(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
