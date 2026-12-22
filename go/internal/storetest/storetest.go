// Package storetest is the store's conformance suite, a normal package so it
// can run against any SQLite driver: store's own tests run it on the app's
// driver, and go/tools/moderncdb, which phase 11 adds, will run it on the
// fallback (architecture 4.1, 13.6, 17). It covers what depends on the driver and the platform: schema
// versions, transactions, the single writer under contention, readers beside
// a writer, two processes on one file, backups beside writes, and a process
// killed inside a write transaction. CI runs it on Linux (section 19,
// "ncruces locking and crash safety on Linux CI").
package storetest

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// crashChild is set only in the child process TestStore_CrashSafety starts:
// the database it must write to and then die inside a transaction.
var crashChild = flag.String("storetest.crash-child", "", "internal: run as the crash-safety child on this database")

// Now is the fixed time the suite stamps rows with.
var Now = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

type suiteCase struct {
	name string
	fn   func(t *testing.T, drv sqlite.Driver)
}

var cases = []suiteCase{
	{"TestStore_MigratesAndRefusesForeignFiles", migratesAndRefuses},
	{"TestStore_NestedWritePanics", nestedWritePanics},
	{"TestStore_WriteRollsBackOnErrorAndPanic", writeRollsBack},
	{"TestStore_WritesSerialize", writesSerialize},
	{"TestStore_ReadersNotBlockedByWriter", readersNotBlocked},
	{"TestStore_ReadPoolRefusesWrites", readPoolRefusesWrites},
	{"TestStore_TwoHandlesOnOneFile", twoHandles},
	{"TestStore_UniqueViolation", uniqueViolation},
	{"TestStore_KV", kv},
	{"TestStore_SearchTokenizer", searchTokenizer},
	{"TestStore_CheckpointTruncatesWAL", checkpointTruncates},
	{"TestStore_BackupBesideWrites", backupBesideWrites},
	{"TestStore_BackupRefusals", backupRefusals},
	{"TestStore_CrashSafety", crashSafety},
	{"TestStore_FilesAreOwnerOnly", filesAreOwnerOnly},
	{"TestStore_StoppedFolderIsOneFile", stoppedFolderIsOneFile},
}

// Run runs every case as a subtest of t against drv.
func Run(t *testing.T, drv sqlite.Driver) {
	if *crashChild != "" {
		t.Run("TestStore_CrashSafety", func(t *testing.T) { runCrashChild(t, drv, *crashChild) })
		return
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.fn(t, drv) })
	}
}

// Open migrates a new database in a temporary folder and closes it when the
// test ends.
func Open(t testing.TB, drv sqlite.Driver) *store.DB {
	t.Helper()
	return OpenAt(t, drv, filepath.Join(t.TempDir(), "klog.sqlite"))
}

// OpenAt opens (and migrates) the database at path.
func OpenAt(t testing.TB, drv sqlite.Driver, path string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), path, drv, store.Options{Migrate: true, Now: func() time.Time { return Now }})
	if err != nil {
		t.Fatalf("store.Open(%s): %v", path, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func write(t testing.TB, db *store.DB, fn func(tx *store.Tx) error) {
	t.Helper()
	if err := db.Write(context.Background(), fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

func putKV(key, value string) func(tx *store.Tx) error {
	return func(tx *store.Tx) error { return store.PutKV(context.Background(), tx, key, value, time.Time{}) }
}

func getKV(t testing.TB, q store.Querier, key string) (string, bool) {
	t.Helper()
	v, ok, err := store.GetKV(context.Background(), q, key, Now)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

func migratesAndRefuses(t *testing.T, drv sqlite.Driver) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "klog.sqlite")

	if _, err := store.Open(ctx, path, drv, store.Options{}); !errors.Is(err, store.ErrNoDatabase) {
		t.Fatalf("missing file without Migrate: %v, want ErrNoDatabase", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Open without Migrate created the file")
	}
	empty := filepath.Join(dir, "empty.sqlite")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, empty, drv, store.Options{}); !errors.Is(err, store.ErrNeedsMigration) {
		t.Fatalf("empty file without Migrate: %v, want ErrNeedsMigration", err)
	}
	db := OpenAt(t, drv, path)
	var appID int64
	if err := db.Read().QueryRowContext(ctx, `PRAGMA application_id`).Scan(&appID); err != nil || appID != store.ApplicationID {
		t.Fatalf("application_id = %d, %v; want %d", appID, err, store.ApplicationID)
	}
	if v, err := store.SchemaVersion(ctx, path, drv); err != nil || v != store.LatestVersion() {
		t.Fatalf("SchemaVersion = %d, %v; want %d", v, err, store.LatestVersion())
	}
	db.Close()
	again, err := store.Open(ctx, path, drv, store.Options{})
	if err != nil {
		t.Fatalf("reopening the current schema without Migrate: %v", err)
	}
	write(t, again, func(tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO schema_versions (version, applied_at) VALUES (999, 0)`)
		return err
	})
	again.Close()
	for _, o := range []store.Options{{}, {Migrate: true, Now: func() time.Time { return Now }}} {
		if _, err := store.Open(ctx, path, drv, o); !errors.Is(err, store.ErrTooNew) {
			t.Errorf("schema 999 with %+v: %v, want ErrTooNew", o, err)
		}
	}

	// Codex review: a too-new or unreadable file must be refused before a
	// write connection exists, so it is left byte for byte as it was, in
	// its own journal mode, with nothing beside it. The too-new copy is put
	// in rollback-journal mode first, so a writer would switch it to WAL.
	tooNew := filepath.Join(dir, "too-new.sqlite")
	copyFile(t, path, tooNew)
	{
		dsn, err := drv.DSN(tooNew, sqlite.Write)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := drv.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`PRAGMA journal_mode = DELETE`); err != nil {
			t.Fatal(err)
		}
		raw.Close()
	}
	corrupt := filepath.Join(dir, "corrupt.sqlite")
	if err := os.WriteFile(corrupt, bytes.Repeat([]byte("not a database "), 512), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{tooNew, corrupt} {
		before, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range []store.Options{{}, {Migrate: true, Now: func() time.Time { return Now }}} {
			if db, err := store.Open(ctx, f, drv, o); err == nil {
				db.Close()
				t.Errorf("%s with %+v opened", filepath.Base(f), o)
			}
		}
		if after, err := os.ReadFile(f); err != nil || !bytes.Equal(before, after) {
			t.Errorf("%s changed: %v", filepath.Base(f), err)
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Stat(f + suffix); err == nil {
				t.Errorf("%s%s left beside a refused file", filepath.Base(f), suffix)
			}
		}
	}

	// A foreign file in WAL mode, and one with a rollback journal, as a
	// Laravel database has: refused, and the rollback one left exactly as it
	// was, with no -wal or -shm beside it.
	for _, journal := range []string{"WAL", "DELETE"} {
		foreign := filepath.Join(dir, "foreign-"+journal+".sqlite")
		dsn, err := drv.DSN(foreign, sqlite.Write)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := drv.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY)`); err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`PRAGMA journal_mode = ` + journal); err != nil {
			t.Fatal(err)
		}
		raw.Close()
		before, err := os.ReadFile(foreign)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range []store.Options{{}, {Migrate: true, Now: func() time.Time { return Now }}} {
			if _, err := store.Open(ctx, foreign, drv, o); !errors.Is(err, store.ErrNotKlog) {
				t.Errorf("foreign %s file with %+v: %v, want ErrNotKlog", journal, o, err)
			}
		}
		if journal != "DELETE" {
			continue
		}
		after, err := os.ReadFile(foreign)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Error("refusing a foreign rollback-journal file changed its bytes")
		}
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if _, err := os.Stat(foreign + suffix); err == nil {
				t.Errorf("refusing a foreign rollback-journal file left %s beside it", suffix)
			}
		}
	}
}

// filesAreOwnerOnly: the database, -wal and -shm are 0600 even in a 0755
// folder (architecture 9.2), including a database an earlier binary left
// readable by others.
func filesAreOwnerOnly(t *testing.T, drv sqlite.Driver) {
	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "klog.sqlite")
	check := func(when string) {
		t.Helper()
		for _, p := range []string{path, path + "-wal", path + "-shm"} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatalf("%s: %v", when, err)
			}
			if st.Mode().Perm() != store.FileMode {
				t.Errorf("%s: %s has mode %v, want %v", when, filepath.Base(p), st.Mode().Perm(), os.FileMode(store.FileMode))
			}
		}
	}
	db := OpenAt(t, drv, path)
	write(t, db, putKV("k", "v"))
	check("after creating")
	db.Close()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	db = OpenAt(t, drv, path)
	write(t, db, putKV("k", "w"))
	check("after reopening a 0644 database")
}

// stoppedFolderIsOneFile: once every handle is closed, reading the version,
// checking integrity or taking a backup leaves no -wal or -shm beside a
// stopped database (architecture 4.6, 8.3).
func stoppedFolderIsOneFile(t *testing.T, drv sqlite.Driver) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "klog.sqlite")
	db := OpenAt(t, drv, path)
	write(t, db, putKV("k", "v"))
	if err := db.Checkpoint(ctx); err != nil {
		t.Fatal(err)
	}
	db.Close()
	only := func(when string) {
		t.Helper()
		entries, _ := os.ReadDir(dir)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if len(names) != 1 || names[0] != "klog.sqlite" {
			t.Errorf("%s: the folder holds %v, want only klog.sqlite", when, names)
		}
	}
	only("after Close")
	if _, err := store.SchemaVersion(ctx, path, drv); err != nil {
		t.Fatal(err)
	}
	only("after SchemaVersion")
	if err := store.IntegrityCheck(ctx, path, drv); err != nil {
		t.Fatal(err)
	}
	only("after IntegrityCheck")
	if err := store.Backup(ctx, drv, path, filepath.Join(t.TempDir(), "backup.sqlite")); err != nil {
		t.Fatal(err)
	}
	only("after Backup")
}

func nestedWritePanics(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = db.Write(ctx, func(tx *store.Tx) error {
			if err := store.PutKV(ctx, tx, "outer", "1", time.Time{}); err != nil {
				return err
			}
			// The outer context, as code inside a callback usually has.
			return db.Write(ctx, func(*store.Tx) error { return nil })
		})
	}()
	if err, _ := recovered.(error); !errors.Is(err, store.ErrNestedWrite) {
		t.Fatalf("nested Write: recovered %v, want a panic with ErrNestedWrite", recovered)
	}
	if _, ok := getKV(t, db.Read(), "outer"); ok {
		t.Fatal("the outer transaction committed after a panic")
	}
	write(t, db, putKV("after", "1"))
	if _, ok := getKV(t, db.Read(), "after"); !ok {
		t.Fatal("the write connection is unusable after the panic")
	}
}

func writeRollsBack(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	boom := errors.New("boom")
	if err := db.Write(ctx, func(tx *store.Tx) error {
		if err := putKV("a", "1")(tx); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("Write returned %v, want the callback's error", err)
	}
	func() {
		defer func() { _ = recover() }()
		_ = db.Write(ctx, func(tx *store.Tx) error {
			_ = putKV("b", "1")(tx)
			panic("in callback")
		})
	}()
	for _, k := range []string{"a", "b"} {
		if _, ok := getKV(t, db.Read(), k); ok {
			t.Errorf("%s survived a rolled-back transaction", k)
		}
	}
	write(t, db, putKV("c", "1"))
}

func checkpointTruncates(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	for i := range 50 {
		write(t, db, putKV("k", string(rune('a'+i%26))))
	}
	if err := db.Checkpoint(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(db.Path() + "-wal"); err == nil && st.Size() != 0 {
		t.Fatalf("-wal is %d bytes after a TRUNCATE checkpoint", st.Size())
	}
}

func uniqueViolation(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	insert := func(tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO tags (name, slug) VALUES ('a', 'a')`)
		return err
	}
	write(t, db, insert)
	err := db.Write(ctx, insert)
	if err == nil || !db.IsUnique(err) || db.IsBusy(err) {
		t.Fatalf("duplicate tag: %v, IsUnique %v", err, db.IsUnique(err))
	}
	if db.IsUnique(errors.New("other")) {
		t.Fatal("IsUnique true for an unrelated error")
	}
}

func kv(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	later := Now.Add(time.Minute)
	write(t, db, func(tx *store.Tx) error {
		if err := store.PutKV(ctx, tx, "forever", "1", time.Time{}); err != nil {
			return err
		}
		return store.PutKV(ctx, tx, "minute", "2", later)
	})
	if v, ok := getKV(t, db.Read(), "minute"); !ok || v != "2" {
		t.Fatalf("live row: %q %v", v, ok)
	}
	if _, ok, _ := store.GetKV(ctx, db.Read(), "minute", later); ok {
		t.Fatal("a row is still live at its expiry")
	}
	var added []bool
	write(t, db, func(tx *store.Tx) error {
		for _, at := range []time.Time{Now, later} {
			ok, err := store.AddKV(ctx, tx, "minute", "3", time.Time{}, at)
			if err != nil {
				return err
			}
			added = append(added, ok)
		}
		return nil
	})
	if added[0] || !added[1] {
		t.Fatalf("AddKV over a live row then an expired one: %v, want [false true]", added)
	}
	var expired int64
	write(t, db, func(tx *store.Tx) error {
		if err := store.PutKV(ctx, tx, "old", "x", Now.Add(-time.Second)); err != nil {
			return err
		}
		var err error
		expired, err = store.DeleteExpiredKV(ctx, tx, Now)
		if err != nil {
			return err
		}
		return store.DeleteKV(ctx, tx, "forever")
	})
	if expired != 1 {
		t.Fatalf("DeleteExpiredKV removed %d rows, want 1", expired)
	}
	if _, ok := getKV(t, db.Read(), "forever"); ok {
		t.Fatal("DeleteKV left the row")
	}
}

// searchTokenizer pins what memories_fts's tokenizer string does on this
// driver's SQLite: stemming, diacritic folding and prefix queries.
func searchTokenizer(t *testing.T, drv sqlite.Driver) {
	db := Open(t, drv)
	ctx := context.Background()
	var memoryID int64
	write(t, db, func(tx *store.Tx) error {
		user, err := store.InsertUser(ctx, tx, store.NewUserRow{Name: "Ana", Email: "ana@example.test", Password: "x"}, Now)
		if err != nil {
			return err
		}
		memoryID, err = store.CreateMemory(ctx, tx, store.NewMemory{UserID: user, Title: store.NewText("Café dishes Nguyễn"),
			Content: store.NewText("birthday"), MemoryDate: store.NewText("2026-01-14 00:00:00")}, Now)
		return err
	})
	// "Nguyễn" carries two marks on one letter; remove_diacritics 1 keeps
	// such a letter, 2 folds it as PHP's index does.
	for _, q := range []string{"cafe", "CAFÉ", "dish", "birth*", "nguyen"} {
		var id int64
		if err := db.Read().QueryRowContext(ctx, `SELECT rowid FROM memories_fts WHERE memories_fts MATCH ?`, q).Scan(&id); err != nil || id != memoryID {
			t.Errorf("MATCH %q: id %d, %v", q, id, err)
		}
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o600); err != nil {
		t.Fatal(err)
	}
}
