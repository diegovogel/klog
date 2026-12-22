package app

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
)

// newTmpApp is an app with its own work folder; Close runs at the end.
func newTmpApp(t *testing.T, cfg *config.Config, lock bool) *App {
	t.Helper()
	a, err := New(context.Background(), cfg, Options{Migrate: true, Lock: lock, Tmp: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a
}

func dataRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

// entries lists the names in dir of the data folder, sorted.
func entries(t *testing.T, root *os.Root, dir string) []string {
	t.Helper()
	es, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range es {
		names = append(names, e.Name())
	}
	return names
}

// lockedByOther reports whether name's exclusive lock is held by another
// open file.
func lockedByOther(t *testing.T, root *os.Root, name string) bool {
	t.Helper()
	release, ok, err := config.TryFlock(root, name, false)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		release()
	}
	return !ok
}

// leave makes dir with a file and a sub-folder in it, as a process that
// is gone would leave it.
func leave(t *testing.T, root *os.Root, dir string) {
	t.Helper()
	if err := root.MkdirAll(dir+"/convert/7", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(dir+"/convert/7/out.jpg", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(dir+"/stray", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// age sets dir's modification time to d before now.
func age(t *testing.T, dataDir, dir string, d time.Duration) {
	t.Helper()
	at := time.Now().Add(-d)
	if err := os.Chtimes(filepath.Join(dataDir, dir), at, at); err != nil {
		t.Fatal(err)
	}
}

// TestTmp_OwnFolderLocked: with Options.Tmp the app has tmp/<pid>/ (0700)
// with an owner.lock it holds for its life, so neither a second taker nor
// a sweep can have it; SpoolDir is its http/. Close removes the folder
// and lets the lock go. Without Options.Tmp there is none.
func TestTmp_OwnFolderLocked(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	a, err := New(context.Background(), cfg, Options{Migrate: true, Tmp: true})
	if err != nil {
		t.Fatal(err)
	}
	want := "tmp/" + strconv.Itoa(os.Getpid())
	if a.Tmp != want || a.SpoolDir() != want+"/http" {
		t.Fatalf("Tmp %q, SpoolDir %q; want %q", a.Tmp, a.SpoolDir(), want)
	}
	if fi, err := root.Lstat(want); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("%s: %v, %v", want, fi, err)
	}
	if fi, err := root.Lstat(want + "/owner.lock"); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("owner.lock: %v, %v", fi, err)
	}
	if names := entries(t, root, want); !slices.Equal(names, []string{"owner.lock"}) {
		t.Errorf("the new folder holds %v", names)
	}
	if !lockedByOther(t, root, want+"/owner.lock") {
		t.Error("owner.lock is not locked")
	}
	if _, _, err := takeTmp(root, os.Getpid(), bytes.NewReader(make([]byte, 64)), &leftovers{}); err == nil {
		t.Error("a second taker got the folder")
	}
	if rep := a.SweepTmp(); len(rep.Removed) != 0 || len(rep.Errors) != 0 {
		t.Errorf("the sweep: %+v", rep)
	}
	if err := root.MkdirAll(a.SpoolDir()+"/req", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(want); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Close left %s: %v", want, err)
	}

	b, err := New(context.Background(), cfg, Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close(context.Background())
	if b.Tmp != "" || b.SpoolDir() != "" {
		t.Errorf("without Options.Tmp: Tmp %q, SpoolDir %q", b.Tmp, b.SpoolDir())
	}
	if names := entries(t, root, "tmp"); len(names) != 0 {
		t.Errorf("tmp/ holds %v", names)
	}
}

// TestTmp_PidReuseEmptied: a folder left under this process's pid by one
// that is gone is emptied once its lock is held, keeping its owner.lock;
// one left without a lock (a start cut before the rename) gets a new one.
// A folder whose lock is held is not taken.
func TestTmp_PidReuseEmptied(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	r := bytes.NewReader(make([]byte, 64))

	leave(t, root, "tmp/4242")
	if err := root.WriteFile("tmp/4242/owner.lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := root.Lstat("tmp/4242/owner.lock")
	if err != nil {
		t.Fatal(err)
	}
	dir, lock, err := takeTmp(root, 4242, r, &leftovers{})
	if err != nil {
		t.Fatal(err)
	}
	if dir != "tmp/4242" {
		t.Errorf("dir %q", dir)
	}
	if names := entries(t, root, dir); !slices.Equal(names, []string{"owner.lock"}) {
		t.Errorf("left %v", names)
	}
	if after, err := root.Lstat("tmp/4242/owner.lock"); err != nil || !os.SameFile(before, after) {
		t.Errorf("owner.lock was replaced: %v", err)
	}
	if !lockedByOther(t, root, "tmp/4242/owner.lock") {
		t.Error("owner.lock is not locked")
	}
	if _, _, err := takeTmp(root, 4242, r, &leftovers{}); err == nil || !strings.Contains(err.Error(), "another process, or another app in this one, holds it") {
		t.Errorf("taking a held folder: %v", err)
	}
	lock.Close()

	leave(t, root, "tmp/4343")
	if err := root.WriteFile("tmp/4343/owner.lock.0011223344556677", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir, lock, err = takeTmp(root, 4343, r, &leftovers{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if names := entries(t, root, dir); !slices.Equal(names, []string{"owner.lock"}) {
		t.Errorf("left %v", names)
	}
	if !lockedByOther(t, root, "tmp/4343/owner.lock") {
		t.Error("owner.lock is not locked")
	}
}

// TestTmp_SweepSkipsLiveOwner: a folder whose owner.lock another process
// holds (a CLI command beside the server) is left with all it holds, and
// so is the app's own.
func TestTmp_SweepSkipsLiveOwner(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	if err := root.MkdirAll("tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	_, other, err := takeTmp(root, 4444, bytes.NewReader(make([]byte, 64)), &leftovers{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	leave(t, root, "tmp/4444")
	age(t, cfg.DataDir, "tmp/4444", time.Hour)
	a := newTmpApp(t, cfg, true)
	leave(t, root, a.Tmp)

	rep := a.sweepTmp(time.Now().Add(time.Hour))
	if len(rep.Removed) != 0 || len(rep.Errors) != 0 {
		t.Errorf("the sweep: %+v", rep)
	}
	for _, dir := range []string{"tmp/4444", a.Tmp} {
		if names := entries(t, root, dir); !slices.Equal(names, []string{"convert", "owner.lock", "stray"}) {
			t.Errorf("%s holds %v", dir, names)
		}
	}
}

// TestTmp_SweepRemovesOrphans: a folder whose owner.lock nobody holds is
// removed, and so is one with no owner.lock that is over a minute old.
// Entries of tmp/ that no process id names are left.
func TestTmp_SweepRemovesOrphans(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	leave(t, root, "tmp/4545")
	if err := root.WriteFile("tmp/4545/owner.lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	leave(t, root, "tmp/4646")
	age(t, cfg.DataDir, "tmp/4646", 2*time.Minute)
	for _, dir := range []string{"tmp/notes", "tmp/0123", "tmp/12345678901"} {
		leave(t, root, dir)
		age(t, cfg.DataDir, dir, time.Hour)
	}
	if err := root.WriteFile("tmp/4747", []byte("a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.MkdirAll("elsewhere", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../elsewhere", filepath.Join(cfg.DataDir, "tmp", "4848")); err != nil {
		t.Fatal(err)
	}
	a := newTmpApp(t, cfg, true)

	rep := a.SweepTmp()
	slices.Sort(rep.Removed)
	if !slices.Equal(rep.Removed, []string{"tmp/4545", "tmp/4646"}) || len(rep.Errors) != 0 {
		t.Errorf("the sweep: %+v", rep)
	}
	want := []string{"0123", "12345678901", "4747", "4848", strconv.Itoa(os.Getpid()), "notes"}
	slices.Sort(want)
	if names := entries(t, root, "tmp"); !slices.Equal(names, want) {
		t.Errorf("tmp/ holds %v, want %v", names, want)
	}
	if _, err := root.Lstat("elsewhere"); err != nil {
		t.Errorf("the symlink's target: %v", err)
	}
}

// TestTmp_SweepSkipsYoungLocklessFolder: a folder with no owner.lock yet
// (a process between creating it and renaming its lock into place) is
// left while it is under a minute old.
func TestTmp_SweepSkipsYoungLocklessFolder(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	if err := root.MkdirAll("tmp/4949", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("tmp/4949/owner.lock.8899aabbccddeeff", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := root.Lstat("tmp/4949")
	if err != nil {
		t.Fatal(err)
	}
	a := newTmpApp(t, cfg, true)
	if rep := a.sweepTmp(fi.ModTime().Add(time.Minute)); len(rep.Removed) != 0 || len(rep.Errors) != 0 {
		t.Errorf("the sweep at one minute: %+v", rep)
	}
	if _, err := root.Lstat("tmp/4949/owner.lock.8899aabbccddeeff"); err != nil {
		t.Fatalf("the young folder: %v", err)
	}
	if rep := a.sweepTmp(fi.ModTime().Add(time.Minute + time.Second)); !slices.Equal(rep.Removed, []string{"tmp/4949"}) {
		t.Errorf("the sweep past one minute: %+v", rep)
	}
}

// TestTmp_LegacySpoolRemoved: phase 3's tmp/http/ is removed by a sweep
// that holds the data folder's lock (serve), and left by one that does
// not.
func TestTmp_LegacySpoolRemoved(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	if err := root.MkdirAll("tmp/http/left-by-a-crash", 0o700); err != nil {
		t.Fatal(err)
	}
	unlocked := newTmpApp(t, cfg, false)
	if rep := unlocked.SweepTmp(); len(rep.Removed) != 0 {
		t.Errorf("a sweep without the data folder's lock: %+v", rep)
	}
	if _, err := root.Lstat("tmp/http/left-by-a-crash"); err != nil {
		t.Fatalf("tmp/http/ without the lock: %v", err)
	}
	if err := unlocked.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	a := newTmpApp(t, cfg, true)
	if rep := a.SweepTmp(); !slices.Equal(rep.Removed, []string{"tmp/http"}) || len(rep.Errors) != 0 {
		t.Errorf("the sweep: %+v", rep)
	}
	if _, err := root.Lstat("tmp/http"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("tmp/http/ is still there: %v", err)
	}
}

// failReader is a random source that fails.
type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("no randomness") }

// TestTmp_TakeErrors: a work folder that cannot be made or locked is an
// error, and a failed new lock leaves no file behind.
func TestTmp_TakeErrors(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	if err := root.MkdirAll("tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("tmp/5050", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := takeTmp(root, 5050, bytes.NewReader(make([]byte, 64)), &leftovers{}); err == nil {
		t.Error("tmp/<pid> as a file: no error")
	}
	if err := root.MkdirAll("tmp/5151/owner.lock", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := takeTmp(root, 5151, bytes.NewReader(make([]byte, 64)), &leftovers{}); err == nil {
		t.Error("owner.lock as a folder: no error")
	}
	if _, _, err := takeTmp(root, 5252, failReader{}, &leftovers{}); err == nil || !strings.Contains(err.Error(), "no randomness") {
		t.Errorf("a failing random source: %v", err)
	}
	if names := entries(t, root, "tmp/5252"); len(names) != 0 {
		t.Errorf("left %v", names)
	}
	if err := root.MkdirAll("tmp/5353/owner.lock.0000000000000000", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := takeTmp(root, 5353, bytes.NewReader(make([]byte, 64)), &leftovers{}); err == nil {
		t.Error("a temporary lock name in use: no error")
	}
	if _, err := New(context.Background(), cfg, Options{Tmp: true, Rand: failReader{}}); err == nil || !strings.Contains(err.Error(), "work folder") {
		t.Errorf("New with a failing work folder: %v", err)
	}
}

// TestTmp_SweepReportsErrors: a tmp/ that cannot be read is reported, not
// fatal.
func TestTmp_SweepReportsErrors(t *testing.T) {
	cfg := testConfig(t)
	a := newTmpApp(t, cfg, true)
	if err := a.Data.RemoveAll(a.Tmp); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.Remove("tmp"); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.WriteFile("tmp", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if rep := a.SweepTmp(); len(rep.Errors) != 1 || len(rep.Removed) != 0 {
		t.Errorf("the sweep: %+v", rep)
	}
	if err := a.Data.Remove("tmp"); err != nil {
		t.Fatal(err)
	}
}

// sweepingReader runs a sweep of dir when takeTmp reads its random name,
// which is between creating the folder and creating its lock.
type sweepingReader struct {
	t       *testing.T
	root    *os.Root
	dir     string
	removed bool
}

func (s *sweepingReader) Read(p []byte) (int, error) {
	removed, err := sweepOne(s.root, s.dir, time.Now(), &leftovers{})
	if err != nil {
		s.t.Error(err)
	}
	s.removed = s.removed || removed
	clear(p)
	return len(p), nil
}

// TestTmp_ReusedOldLocklessFolderSurvivesASweep: a folder a gone process
// left under this pid with no owner.lock and an old modification time
// (killed between creating it and renaming its lock into place) is made
// young again before the lock exists, so a sweep in that window leaves it
// and the start succeeds.
func TestTmp_ReusedOldLocklessFolderSurvivesASweep(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	if err := root.MkdirAll("tmp/5454", 0o700); err != nil {
		t.Fatal(err)
	}
	age(t, cfg.DataDir, "tmp/5454", time.Hour)
	r := &sweepingReader{t: t, root: root, dir: "tmp/5454"}
	_, lock, err := takeTmp(root, 5454, r, &leftovers{})
	if err != nil {
		t.Fatalf("takeTmp: %v", err)
	}
	defer lock.Close()
	if r.removed {
		t.Error("the sweep removed the folder being taken")
	}
	if !lockedByOther(t, root, "tmp/5454/owner.lock") {
		t.Error("owner.lock is not locked")
	}
}

// TestTmp_LockReplacedWhileTakenIsAnError: when owner.lock is removed or
// replaced between taking its lock and returning (a sweep in another
// process got there first), takeTmp fails instead of running with a lock
// on a file no one else can see.
func TestTmp_LockReplacedWhileTakenIsAnError(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	defer func(f func()) { beforeSameFile = f }(beforeSameFile)
	for _, tc := range []struct {
		pid    int
		change func(name string) error
	}{
		{5555, func(name string) error { return root.Remove(name) }},
		{5656, func(name string) error {
			if err := root.Remove(name); err != nil {
				return err
			}
			return root.WriteFile(name, nil, 0o600)
		}},
	} {
		name := "tmp/" + strconv.Itoa(tc.pid) + "/owner.lock"
		beforeSameFile = func() {
			if err := tc.change(name); err != nil {
				t.Fatal(err)
			}
		}
		if _, lock, err := takeTmp(root, tc.pid, bytes.NewReader(make([]byte, 64)), &leftovers{}); err == nil || !strings.Contains(err.Error(), "changed while it was being locked") {
			if lock != nil {
				lock.Close()
			}
			t.Errorf("pid %d: %v", tc.pid, err)
		}
	}
}

// TestTmp_CloseRunningLeavesTheFolder: a close that left requests running
// does not remove the work folder (a request may still spool into it, and
// a failed removal would be the stop's error); it lets the lock go, so the
// next start's sweep removes it.
func TestTmp_CloseRunningLeavesTheFolder(t *testing.T) {
	cfg := testConfig(t)
	root := dataRoot(t, cfg.DataDir)
	a, err := New(context.Background(), cfg, Options{Migrate: true, Lock: true, Tmp: true})
	if err != nil {
		t.Fatal(err)
	}
	dir := a.Tmp
	if err := root.MkdirAll(a.SpoolDir()+"/req", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.CloseRunning(); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(dir + "/http/req"); err != nil {
		t.Fatalf("CloseRunning removed the work folder: %v", err)
	}
	if lockedByOther(t, root, dir+"/owner.lock") {
		t.Fatal("CloseRunning kept the folder's lock")
	}
	// A start under another pid sweeps it (TestTmp_SweepRemovesOrphans);
	// one under the same pid takes it and empties it.
	b := newTmpApp(t, cfg, true)
	if names := entries(t, root, b.Tmp); b.Tmp != dir || !slices.Equal(names, []string{"owner.lock"}) {
		t.Errorf("the next start: %s holds %v", b.Tmp, names)
	}
}

// What a killed klog's browser used under /tmp goes with its work folder.
func TestSweepTmp_RemovesAGoneProcesssShortTemps(t *testing.T) {
	gone := exec.Command("/usr/bin/true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(gone.Process.Pid)
	a := newTmpApp(t, testConfig(t), false)
	for _, lock := range []bool{true, false} {
		temp, err := os.MkdirTemp("/tmp", "klog-"+pid+"-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(temp) })
		dir := filepath.Join(a.Config.DataDir, "tmp", pid)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if lock {
			if err := os.WriteFile(filepath.Join(dir, "owner.lock"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if rep := a.sweepTmp(time.Now().Add(time.Hour)); len(rep.Errors) != 0 || len(rep.Removed) != 1 {
			t.Fatalf("sweep: %+v", rep)
		}
		if _, err := os.Stat(temp); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("with a lock file %v: %v", lock, err)
		}
	}
}
