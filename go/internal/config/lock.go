package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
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
		return nil, fmt.Errorf("%w (it holds %s); stop it first", ErrDataDirInUse, filepath.Join(dir, LockName))
	}
	return nil, fmt.Errorf("locking %s: %w", filepath.Join(dir, LockName), err)
}
