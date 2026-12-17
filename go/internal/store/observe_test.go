package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func TestObserveStatements_ReadsAndWrites(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	var outer, inner []string
	ctx := store.ObserveStatements(context.Background(), func(q string) { outer = append(outer, q) })
	nested := store.ObserveStatements(ctx, func(q string) { inner = append(inner, q) })

	var n int
	if err := db.Read().QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Read().QueryContext(nested, `SELECT 1`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Close()
	err = db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.ExecContext(tx.Context(), `DELETE FROM kv`); err != nil {
			return err
		}
		if err := tx.QueryRowContext(tx.Context(), `SELECT count(*) FROM kv`).Scan(&n); err != nil {
			return err
		}
		rows, err := tx.QueryContext(tx.Context(), `SELECT 2`)
		if err != nil {
			return err
		}
		return rows.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	// Unobserved contexts report nothing.
	if err := db.Read().QueryRowContext(context.Background(), `SELECT 3`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if want := []string{`SELECT count(*) FROM users`, `SELECT 1`, `DELETE FROM kv`, `SELECT count(*) FROM kv`, `SELECT 2`}; !slices.Equal(outer, want) {
		t.Errorf("outer observer saw %q, want %q", outer, want)
	}
	if want := []string{`SELECT 1`}; !slices.Equal(inner, want) {
		t.Errorf("inner observer saw %q, want %q", inner, want)
	}
}
