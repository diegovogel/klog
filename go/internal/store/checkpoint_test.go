package store_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

// Codex review: with a reader holding the WAL, PRAGMA wal_checkpoint
// (TRUNCATE) waits out the busy timeout and answers busy in its result row,
// not as an error, so Checkpoint reported success and left the WAL.
func TestCheckpoint_ReportsAReaderHoldingTheWAL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t, sqlite.Default)
	if err := db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO app_settings (key, value) VALUES ('k', 'v')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	dsn, err := sqlite.Default.DSN(db.Path(), sqlite.Read)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := sqlite.Default.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	conn, err := reader.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM app_settings`).Scan(&n); err != nil {
		t.Fatal(err)
	}

	if err := db.Checkpoint(ctx); err == nil || !strings.Contains(err.Error(), "not truncated") {
		t.Errorf("checkpoint under a held reader: %v, want an error", err)
	}

	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := db.Checkpoint(ctx); err != nil {
		t.Fatalf("checkpoint once the reader is done: %v", err)
	}
	if st, err := os.Stat(db.Path() + "-wal"); err == nil && st.Size() != 0 {
		t.Errorf("the WAL is %d bytes after a clean checkpoint", st.Size())
	}
}
