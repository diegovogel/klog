package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
)

func TestInList_Placeholders(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{1, `SELECT id FROM tags WHERE id IN (?) AND x = ?`},
		{2, `SELECT id FROM tags WHERE id IN (?, ?) AND x = ?`},
		{4, `SELECT id FROM tags WHERE id IN (?, ?, ?, ?) AND x = ?`},
	} {
		if got := inList(`SELECT id FROM tags WHERE id IN (?) AND x = ?`, c.n); got != c.want {
			t.Errorf("inList(%d) = %q, want %q", c.n, got, c.want)
		}
	}
	// Every constant it is used on has exactly one list.
	for _, q := range []string{detachMemoryTagsSQL, cardMediaSQL, cardClippingsSQL, cardScreenshotsSQL, cardTagsSQL, cardChildrenSQL, cardUsersSQL} {
		if got := inList(q, 3); strings.Count(got, "?") != strings.Count(q, "?")+2 {
			t.Errorf("inList(%.30q, 3) = %q", q, got)
		}
	}
	for _, c := range []struct {
		name, query string
		n           int
	}{
		{"no values", `SELECT 1 WHERE 1 IN (?)`, 0},
		{"negative", `SELECT 1 WHERE 1 IN (?)`, -1},
		{"no list", `SELECT 1 WHERE 1 = ?`, 1},
		{"two lists", `SELECT 1 WHERE 1 IN (?) AND 2 IN (?)`, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Errorf("inList(%q, %d) did not panic", c.query, c.n)
				}
			}()
			inList(c.query, c.n)
		})
	}
}

// TestSQLiteNumeric_AffinityRule: the texts SQLite's numeric affinity turns
// into numbers, so memory:delete --before matches nothing with them on
// PHP's NUMERIC column (D65; golden memory_dates.json's delete side).
func TestSQLiteNumeric_AffinityRule(t *testing.T) {
	numeric := []string{"2024", "20240601", " 3", "3 ", "\t3\n", "3.5", ".5", "5.", "3e0", "1e999", "+3", "-3",
		"\v\f\r3", "3E+2", "-.5e-3", "0"}
	text := []string{"2024-06-01", "0x1", "3a", "", "  ", ".", "+", "e5", "1e", "1e+", "3 3", "1.2.3", "a", "２０２４"}
	for _, s := range numeric {
		if !sqliteNumeric(s) {
			t.Errorf("sqliteNumeric(%q) = false, want true", s)
		}
	}
	for _, s := range text {
		if sqliteNumeric(s) {
			t.Errorf("sqliteNumeric(%q) = true, want false", s)
		}
	}
	// The engine agrees: a NUMERIC column stores exactly the numeric
	// texts as numbers.
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "klog.sqlite"), sqlite.Default, Options{Migrate: true, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = db.Write(ctx, func(tx *Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE affinity (v NUMERIC)`); err != nil {
			return err
		}
		for _, s := range append(numeric, text...) {
			var typ string
			if err := tx.QueryRowContext(ctx, `INSERT INTO affinity (v) VALUES (?) RETURNING typeof(v)`, s).Scan(&typ); err != nil {
				return err
			}
			if got := typ != "text"; got != sqliteNumeric(s) {
				t.Errorf("SQLite stores %q as %s, sqliteNumeric says %v", s, typ, sqliteNumeric(s))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
