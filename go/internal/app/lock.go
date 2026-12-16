package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// lockName is the file serve holds an exclusive flock on for its lifetime
// (architecture 8.1, 9.2), so a second server started on the same data
// folder (an overlapping restart) refuses before it migrates the database
// or sweeps the running server's spool.
const lockName = "klog.lock"

// ErrServerRunning is New's error when another process holds the data
// folder's lock.
var ErrServerRunning = errors.New("another klog server is running on this data folder")

// lockData takes the exclusive lock without waiting. The lock belongs to
// the open file: closing it releases the lock, as does the process ending.
func lockData(root *os.Root, dir string) (*os.File, error) {
	f, err := root.OpenFile(lockName, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", filepath.Join(dir, lockName), err)
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err == nil {
		return f, nil
	}
	_ = f.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("%w (it holds %s); stop it first", ErrServerRunning, filepath.Join(dir, lockName))
	}
	return nil, fmt.Errorf("locking %s: %w", filepath.Join(dir, lockName), err)
}
