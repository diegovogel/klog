package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func pragma(t *testing.T, dsn, name string) string {
	t.Helper()
	db, err := Default.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v string
	if err := db.QueryRow("PRAGMA " + name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

func TestDSN_PragmasPerMode(t *testing.T) {
	// A folder name with the characters SQLite's URI parser treats as syntax.
	dir := filepath.Join(t.TempDir(), "a?b#c%d e")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "klog.sqlite")
	w, err := Default.DSN(path, Write)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"journal_mode": "wal", "synchronous": "1", "foreign_keys": "1", "busy_timeout": "5000",
		"trusted_schema": "0", "query_only": "0",
	} {
		if got := pragma(t, w, name); got != want {
			t.Errorf("write %s = %s, want %s", name, got, want)
		}
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the write connection did not create the file at the escaped path: %v", err)
	}
	r, _ := Default.DSN(path, Read)
	for name, want := range map[string]string{"query_only": "1", "foreign_keys": "1", "busy_timeout": "5000"} {
		if got := pragma(t, r, name); got != want {
			t.Errorf("read %s = %s, want %s", name, got, want)
		}
	}
	if _, err := Default.DSN(path, Mode(99)); err == nil {
		t.Fatal("unknown mode accepted")
	}
}

func TestImmutable_LeavesNoFilesBeside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.sqlite")
	w, _ := Default.DSN(path, Write)
	db, err := Default.Open(w)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode = DELETE; CREATE TABLE t (x)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	im, _ := Default.DSN(path, Immutable)
	db, err = Default.Open(im)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO t VALUES (1)`); err == nil {
		t.Fatal("an immutable connection wrote")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("files beside the source: %d entries, want 1", len(entries))
	}
}

func TestErrors_Classified(t *testing.T) {
	w, _ := Default.DSN(filepath.Join(t.TempDir(), "x.sqlite"), Write)
	db, err := Default.Open(w)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, u TEXT UNIQUE); INSERT INTO t VALUES (1, 'a')`); err != nil {
		t.Fatal(err)
	}
	_, uniq := db.Exec(`INSERT INTO t VALUES (2, 'a')`)
	_, pk := db.Exec(`INSERT INTO t VALUES (1, 'b')`)
	if !Default.IsUnique(uniq) || !Default.IsUnique(pk) {
		t.Fatalf("IsUnique: %v %v", uniq, pk)
	}
	if Default.IsUnique(errors.New("x")) || Default.IsBusy(uniq) {
		t.Fatal("misclassified")
	}
}

func TestFTS5_Registered(t *testing.T) {
	w, _ := Default.DSN(filepath.Join(t.TempDir(), "x.sqlite"), Write)
	db, err := Default.Open(w)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE VIRTUAL TABLE f USING fts5(a, tokenize = 'porter unicode61 remove_diacritics 2')`); err != nil {
		t.Fatal(err)
	}
}

// A -wal file the driver creates takes the database file's mode, so a
// 0600 database never gets a world-readable -wal in a 0755 folder.
func TestDSN_WALTakesTheDatabaseMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a?b#c%d e&f=g+h")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "klog.sqlite")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w, _ := Default.DSN(path, Write)
	db, err := Default.Open(w)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE t (x)`); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("-wal mode %v, want 0600", st.Mode().Perm())
	}
}
