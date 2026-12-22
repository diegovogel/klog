package app

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/proc"
)

// The per-process work folders under the data folder's tmp/ (architecture
// 9.2): each process that does work there has tmp/<pid>/ and holds an
// exclusive flock on its owner.lock for its life, so a folder whose lock
// can be taken without waiting belongs to a process that is gone.
const (
	tmpRoot   = "tmp"
	ownerLock = "owner.lock"
	// legacySpool is phase 3's request spool, tmp/http/, from before the
	// per-process folders: only a server wrote there.
	legacySpool = "tmp/http"
	// locklessAge is how old a folder with no owner.lock must be before
	// the sweep removes it: a starting process creates its folder and
	// then its lock within milliseconds.
	locklessAge = time.Minute
)

// takeTmp creates tmp/<pid>/ (0700) and takes the exclusive lock on its
// owner.lock, without waiting; a lock another holds is an error. It
// returns the folder's path in the data root and the lock's open file,
// whose closing releases the lock.
//
// A folder left under the same pid by a process that is gone (pid reuse)
// is emptied, its owner.lock kept, once the lock is held and what still
// runs in it is stopped. A new lock file
// is created as owner.lock.<random> with O_EXCL, locked, and only then
// renamed to owner.lock, so a sweep in another process never finds an
// owner.lock that exists but is not locked yet.
func takeTmp(root *os.Root, pid int, r io.Reader, left *leftovers) (dir string, lock *os.File, err error) {
	dir = tmpRoot + "/" + strconv.Itoa(pid)
	if err := root.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("creating %s: %w", dir, err)
	}
	// A folder a gone process left under this pid may be old and have no
	// owner.lock yet; a sweep would remove it before the lock below is
	// created. Making it young keeps the sweep's age rule off it.
	now := time.Now()
	if err := root.Chtimes(dir, now, now); err != nil {
		return "", nil, fmt.Errorf("touching %s: %w", dir, err)
	}
	name := dir + "/" + ownerLock
	f, err := root.OpenFile(name, os.O_RDWR, 0)
	switch {
	case err == nil:
		if err := lockNB(f); err != nil {
			_ = f.Close()
			return "", nil, fmt.Errorf("locking %s: %w", name, err)
		}
	case errors.Is(err, fs.ErrNotExist):
		if f, err = newOwnerLock(root, dir, r); err != nil {
			return "", nil, err
		}
	default:
		return "", nil, fmt.Errorf("opening %s: %w", name, err)
	}
	left.stop(root, dir)
	if err := emptyExcept(root, dir, ownerLock); err != nil {
		_ = f.Close()
		return "", nil, err
	}
	// The sweep of another process removes a folder only while holding its
	// owner.lock, so the name must still be the file this process locked.
	beforeSameFile()
	if err := sameFile(root, name, f); err != nil {
		_ = f.Close()
		return "", nil, err
	}
	return dir, f, nil
}

// beforeSameFile runs between taking the lock and checking it is still
// owner.lock; tests replace it to change the folder there.
var beforeSameFile = func() {}

// newOwnerLock creates dir/owner.lock under a temporary name, locks it and
// renames it into place.
func newOwnerLock(root *os.Root, dir string, r io.Reader) (*os.File, error) {
	b := make([]byte, 8)
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, fmt.Errorf("naming %s: %w", ownerLock, err)
	}
	tmp := dir + "/" + ownerLock + "." + hex.EncodeToString(b)
	f, err := root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("creating %s: %w", tmp, err)
	}
	if err := lockNB(f); err != nil {
		_ = f.Close()
		_ = root.Remove(tmp)
		return nil, fmt.Errorf("locking %s: %w", tmp, err)
	}
	if err := root.Rename(tmp, dir+"/"+ownerLock); err != nil {
		_ = f.Close()
		_ = root.Remove(tmp)
		return nil, fmt.Errorf("placing %s: %w", dir+"/"+ownerLock, err)
	}
	return f, nil
}

// emptyExcept removes everything in dir but keep.
func emptyExcept(root *os.Root, dir, keep string) error {
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	for _, e := range entries {
		if e.Name() == keep {
			continue
		}
		if err := root.RemoveAll(dir + "/" + e.Name()); err != nil {
			return fmt.Errorf("emptying %s: %w", dir, err)
		}
	}
	return nil
}

// sameFile checks that name in root is the open file f.
func sameFile(root *os.Root, name string, f *os.File) error {
	held, err := f.Stat()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	now, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("%s changed while it was being locked: %w", name, err)
	}
	if !os.SameFile(held, now) {
		return fmt.Errorf("%s changed while it was being locked", name)
	}
	return nil
}

// errLockHeld is lockNB's error when another open file holds the lock.
// flock is per open file, so that can be this process too: a second app
// on the same data folder with Options.Tmp (a test running serve beside a
// testkit app, say).
var errLockHeld = errors.New("another process, or another app in this one, holds it")

// lockNB takes f's exclusive flock without waiting.
func lockNB(f *os.File) error {
	err := config.FlockNB(f, syscall.LOCK_EX)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errLockHeld
	}
	return err
}

// leftovers stops the programs a gone process left running in a work
// folder, which a killed server's Chromium or FFmpeg does, and keeps count.
type leftovers struct {
	programs []string // configured program names, beside proc's own
	killed   int
	errs     []error
}

func (a *App) leftovers() *leftovers {
	l := &leftovers{}
	m := a.Config.Media
	for _, path := range []string{m.ChromiumPath, m.FFmpegPath, m.FFprobePath} {
		if path != "" {
			l.programs = append(l.programs, filepath.Base(path))
		}
	}
	return l
}

func (l *leftovers) stop(root *os.Root, dir string) {
	n, err := proc.KillUsing(filepath.Join(root.Name(), dir), l.programs...)
	l.killed += n
	if err != nil {
		l.errs = append(l.errs, err)
	}
}

// SweepReport is what SweepTmp removed and what it could not.
type SweepReport struct {
	Removed []string // folders, as paths in the data root
	Killed  int      // programs found running in them
	Errors  []error
}

// SweepTmp removes the work folders of processes that are gone (at serve
// start; later also in the 04:30 housekeeping): every tmp/<n>/ but the
// app's own whose owner.lock it can lock without waiting, removed while it
// holds that lock, and every tmp/<n>/ with no owner.lock whose modification
// time is more than a minute old by the wall clock (not the app's Clock:
// it is compared with the file system's times). A folder whose lock is held belongs to a
// live process, such as a CLI command run beside the server, and is left.
// With the data folder's lock held (serve), phase 3's tmp/http/ is removed
// too. Entries of tmp/ that are not such folders are left alone.
//
// What still runs in a folder that is being removed is killed first.
func (a *App) SweepTmp() SweepReport { return a.sweepTmp(time.Now()) }

func (a *App) sweepTmp(now time.Time) (rep SweepReport) {
	left := a.leftovers()
	defer func() {
		rep.Killed = left.killed
		rep.Errors = append(rep.Errors, left.errs...)
	}()
	entries, err := fs.ReadDir(a.Data.FS(), tmpRoot)
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("reading %s: %w", tmpRoot, err))
		return rep
	}
	for _, e := range entries {
		dir := tmpRoot + "/" + e.Name()
		if !e.IsDir() || dir == a.Tmp {
			continue
		}
		if dir == legacySpool {
			if a.lock == nil {
				continue
			}
			if err := a.Data.RemoveAll(dir); err != nil {
				rep.Errors = append(rep.Errors, fmt.Errorf("removing %s: %w", dir, err))
				continue
			}
			rep.Removed = append(rep.Removed, dir)
			continue
		}
		if !isPid(e.Name()) {
			continue
		}
		removed, err := sweepOne(a.Data, dir, now, left)
		if err != nil {
			rep.Errors = append(rep.Errors, err)
		}
		if removed {
			rep.Removed = append(rep.Removed, dir)
		}
	}
	return rep
}

// sweepOne removes one tmp/<n>/ if its owner is gone.
func sweepOne(root *os.Root, dir string, now time.Time, left *leftovers) (bool, error) {
	name := dir + "/" + ownerLock
	f, err := root.OpenFile(name, os.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		fi, err := root.Lstat(dir)
		if err != nil {
			return false, fmt.Errorf("%s: %w", dir, err)
		}
		if now.Sub(fi.ModTime()) <= locklessAge {
			return false, nil
		}
		left.stop(root, dir)
		if err := removeFolder(root, dir); err != nil {
			return false, err
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("opening %s: %w", name, err)
	}
	defer f.Close()
	if err := lockNB(f); errors.Is(err, errLockHeld) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("locking %s: %w", name, err)
	}
	left.stop(root, dir)
	if err := removeFolder(root, dir); err != nil {
		return false, err
	}
	return true, nil
}

// removeFolder removes dir, trying again while it fails: a program killed
// a moment ago may still be finishing a file in it.
func removeFolder(root *os.Root, dir string) error {
	err := root.RemoveAll(dir)
	for range 3 {
		if err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
		err = root.RemoveAll(dir)
	}
	if err != nil {
		return fmt.Errorf("removing %s: %w", dir, err)
	}
	return nil
}

// isPid is a folder name a process id gives: decimal digits, no leading
// zero.
func isPid(s string) bool {
	if s == "" || s[0] == '0' || len(s) > 10 {
		return false
	}
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
