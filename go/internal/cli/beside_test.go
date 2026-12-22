package cli

import (
	"context"
	"os"
	"testing"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// holdReader keeps a read transaction open on a second connection until the
// test ends, as a page load or a backup does.
func holdReader(t *testing.T, a *testkit.App) {
	t.Helper()
	ctx := context.Background()
	dsn, err := sqlite.Default.DSN(a.Store.Path(), sqlite.Read)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sqlite.Default.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	tx, err := reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
}

// A command whose work is committed exits 0 while something reads the
// database: it closes without the TRUNCATE checkpoint, which would wait out
// the busy timeout and fail.
func TestCLI_SucceedsBesideAReader(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "member@example.test", store.RoleMember)
	a.CreateMemory(t, testkit.Title("word"))
	holdReader(t, a)
	for _, args := range [][]string{
		{"search", "reindex"},
		{"user", "change-role", "member@example.test", "admin"},
		{"memories", "delete", "-n"},
	} {
		if code, out, errOut := run(t, backupEnv(a), args...); code != 0 || errOut != "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
}

// On a stopped data folder a command still leaves one database file: SQLite
// checkpoints when the last connection closes.
func TestCLI_LeavesOneFileOnAStoppedDataFolder(t *testing.T) {
	ctx := context.Background()
	env, _ := testEnv(t)
	cfg, err := config.Load(env, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(ctx, cfg, app.Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, env, "search", "reindex"); code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if st, err := os.Stat(cfg.DatabasePath() + "-wal"); err == nil && st.Size() != 0 {
		t.Errorf("the WAL holds %d bytes after the command", st.Size())
	}
}
