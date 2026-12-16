package storetest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// increment is a read-modify-write of one counter inside a transaction:
// lost updates show as a short final count.
func increment(ctx context.Context, tx *store.Tx, key string) error {
	v, _, err := store.GetKV(ctx, tx, key, Now)
	if err != nil {
		return err
	}
	n, _ := strconv.Atoi(v)
	return store.PutKV(ctx, tx, key, strconv.Itoa(n+1), time.Time{})
}

func counter(t testing.TB, q store.Querier, key string) int {
	t.Helper()
	v, _ := getKV(t, q, key)
	n, _ := strconv.Atoi(v)
	return n
}

func writesSerialize(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	const workers, each = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*each)
	for range workers {
		wg.Go(func() {
			for range each {
				errs <- db.Write(ctx, func(tx *store.Tx) error { return increment(ctx, tx, "n") })
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Write: %v", err)
		}
	}
	if got := counter(t, db.Read(), "n"); got != workers*each {
		t.Fatalf("counter = %d, want %d (lost updates)", got, workers*each)
	}
}

func readersNotBlocked(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	write(t, db, putKV("v", "old"))
	inside, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- db.Write(ctx, func(tx *store.Tx) error {
			if err := store.PutKV(ctx, tx, "v", "new", time.Time{}); err != nil {
				return err
			}
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	v, _, err := store.GetKV(readCtx, db.Read(), "v", Now)
	close(release)
	if err != nil || v != "old" {
		t.Fatalf("read during an open write: %q, %v; want the committed %q without waiting", v, err, "old")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v, _ := getKV(t, db.Read(), "v"); v != "new" {
		t.Fatalf("after commit: %q", v)
	}
}

func readPoolRefusesWrites(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	if _, err := db.Read().ExecContext(context.Background(), `INSERT INTO kv (key, value) VALUES ('x', 'y')`); err == nil {
		t.Fatal("the read pool accepted a write")
	}
}

// twoHandles is a CLI command beside a running server: two DB values on one
// file, each with its own writer, writing at once. busy_timeout makes each
// wait for the other instead of failing.
func twoHandles(t *testing.T, drv sqlite.Driver) {
	path := filepath.Join(t.TempDir(), "klog.sqlite")
	a := OpenAt(t, drv, path)
	b := OpenAt(t, drv, path)
	ctx := context.Background()
	const each = 40
	var wg sync.WaitGroup
	errs := make(chan error, 2*each)
	for _, db := range []*store.DB{a, b} {
		wg.Go(func() {
			for range each {
				errs <- db.Write(ctx, func(tx *store.Tx) error { return increment(ctx, tx, "n") })
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("write from one of two handles: %v (busy: %v)", err, a.IsBusy(err))
		}
	}
	if got := counter(t, a.Read(), "n"); got != 2*each {
		t.Fatalf("counter = %d, want %d", got, 2*each)
	}
}

// backupBesideWrites runs a backup while a writer commits pairs of rows in
// single transactions: the snapshot must hold whole pairs only, and as many
// as had committed at some instant during the backup.
func backupBesideWrites(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var writeErr error
	committed := 0
	var mu sync.Mutex
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			err := db.Write(ctx, func(tx *store.Tx) error {
				if err := store.PutKV(ctx, tx, fmt.Sprintf("a:%06d", i), "x", time.Time{}); err != nil {
					return err
				}
				return store.PutKV(ctx, tx, fmt.Sprintf("b:%06d", i), "x", time.Time{})
			})
			mu.Lock()
			if err != nil {
				writeErr = err
				mu.Unlock()
				return
			}
			committed = i + 1
			mu.Unlock()
		}
	})
	for {
		mu.Lock()
		n := committed
		mu.Unlock()
		if n >= 20 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	before := committed
	mu.Unlock()
	dest := filepath.Join(t.TempDir(), "backup.sqlite")
	backupErr := store.Backup(ctx, drv, db.Path(), dest)
	mu.Lock()
	after := committed
	mu.Unlock()
	close(stop)
	wg.Wait()
	if writeErr != nil {
		t.Fatalf("write beside the backup: %v", writeErr)
	}
	if backupErr != nil {
		t.Fatalf("Backup: %v", backupErr)
	}

	st, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v, want 0600", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(filepath.Dir(dest))
	if len(entries) != 1 {
		t.Errorf("backup folder holds %d entries, want only the backup (no temporary folder)", len(entries))
	}
	if v, err := store.SchemaVersion(ctx, dest, drv); err != nil || v != store.LatestVersion() {
		t.Fatalf("backup schema version %d, %v", v, err)
	}
	snap, err := store.Open(ctx, dest, drv, store.Options{})
	if err != nil {
		t.Fatalf("opening the backup: %v", err)
	}
	defer snap.Close()
	var as, bs int
	if err := snap.Read().QueryRowContext(ctx, `SELECT count(*) FROM kv WHERE key LIKE 'a:%'`).Scan(&as); err != nil {
		t.Fatal(err)
	}
	if err := snap.Read().QueryRowContext(ctx, `SELECT count(*) FROM kv WHERE key LIKE 'b:%'`).Scan(&bs); err != nil {
		t.Fatal(err)
	}
	if as != bs {
		t.Fatalf("snapshot holds %d a-rows and %d b-rows: a transaction was split", as, bs)
	}
	if as < before || as > after {
		t.Fatalf("snapshot holds %d pairs; %d had committed when the backup started and %d when it ended", as, before, after)
	}
	if err := store.IntegrityCheck(ctx, dest, drv); err != nil {
		t.Fatal(err)
	}
}

func backupRefusals(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	dir := t.TempDir()
	dest := filepath.Join(dir, "exists.sqlite")
	if err := os.WriteFile(dest, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Backup(ctx, drv, db.Path(), dest); !errors.Is(err, store.ErrBackupExists) {
		t.Fatalf("existing destination: %v, want ErrBackupExists", err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "keep me" {
		t.Fatal("the existing destination was changed")
	}
	if err := store.Backup(ctx, drv, filepath.Join(dir, "missing.sqlite"), filepath.Join(dir, "x.sqlite")); err == nil {
		t.Fatal("backup of a missing database succeeded")
	}
	if err := store.Backup(ctx, drv, db.Path(), filepath.Join(dir, "no-such-folder", "x.sqlite")); err == nil {
		t.Fatal("backup into a missing folder succeeded")
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), ".klog-backup-") {
			t.Errorf("temporary folder left behind: %s", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// crashSafety starts a child process that commits rows, opens another
// write transaction and is killed with SIGKILL inside it. After the crash
// the committed rows are there, the uncommitted ones are not, the file
// passes integrity_check and a new writer can write.
func crashSafety(t *testing.T, drv sqlite.Driver) {
	if testing.Short() {
		t.Skip("starts a child process")
	}
	path := filepath.Join(t.TempDir(), "klog.sqlite")
	db := OpenAt(t, drv, path)
	db.Close()

	pattern := "^" + strings.SplitN(t.Name(), "/", 2)[0] + "$/^TestStore_CrashSafety$"
	cmd := exec.Command(os.Args[0], "-test.run="+pattern, "-test.count=1", "-storetest.crash-child="+path)
	cmd.Env = os.Environ()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if sc.Text() == crashReadyLine {
				ready <- nil
				return
			}
		}
		ready <- fmt.Errorf("child ended without %q: %v", crashReadyLine, sc.Err())
	}()
	select {
	case err := <-ready:
		if err != nil {
			cmd.Process.Kill()
			cmd.Wait()
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatal("the crash child did not get ready")
	}
	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	if err := store.IntegrityCheck(context.Background(), path, drv); err != nil {
		t.Fatalf("after the crash: %v", err)
	}
	after := OpenAt(t, drv, path)
	if got := counter(t, after.Read(), "committed"); got != crashCommits {
		t.Fatalf("committed counter = %d after the crash, want %d", got, crashCommits)
	}
	if _, ok := getKV(t, after.Read(), "uncommitted"); ok {
		t.Fatal("a row of the killed transaction survived")
	}
	write(t, after, putKV("after-crash", "1"))
}

const (
	crashReadyLine = "storetest: inside the transaction"
	crashCommits   = 30
)

// runCrashChild is the child side of crashSafety. It never returns: the
// parent kills it while it waits inside a write transaction.
func runCrashChild(t *testing.T, drv sqlite.Driver, path string) {
	db, err := store.Open(context.Background(), path, drv, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for range crashCommits {
		if err := db.Write(ctx, func(tx *store.Tx) error { return increment(ctx, tx, "committed") }); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.WriteFor(ctx, time.Hour, func(tx *store.Tx) error {
		for i := range 500 {
			if err := store.PutKV(ctx, tx, "uncommitted", strconv.Itoa(i), time.Time{}); err != nil {
				return err
			}
		}
		fmt.Println(crashReadyLine)
		time.Sleep(time.Hour)
		return nil
	})
	t.Fatal("unreachable: the crash child returned")
}
