package memories_test

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Helpers of the memories tests. Tests may hold SQL; production code here
// may not.

// deps is the app's memories.Deps, with the test clock and random source.
func deps(a *testkit.App) memories.Deps {
	return memories.Deps{DB: a.Store, Data: a.Data, Now: a.Clock().Now, Rand: a.Rand, Logger: a.Logger, Removals: a.Removals}
}

// write runs fn in one Write and fails the test on an error.
func write(t *testing.T, a *testkit.App, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return fn(tx.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
}

// count runs a count(*) query.
func count(t *testing.T, q store.Querier, query string, args ...any) int {
	t.Helper()
	var n int
	if err := q.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ids runs a query of one integer column.
func ids(t *testing.T, q store.Querier, query string, args ...any) []int64 {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// searchIDs is what PHP's SearchService finds for one word: the memories
// whose search row matches its sanitized form, token* (phase 7 brings the
// search page; these tests assert the index it reads).
func searchIDs(t *testing.T, q store.Querier, word string) []int64 {
	t.Helper()
	return ids(t, q, `SELECT rowid FROM memories_fts WHERE memories_fts MATCH ? ORDER BY rowid`, word+"*")
}

// tagNames is the tag_names of a memory's search row; ok is false when the
// memory has none.
func tagNames(t *testing.T, q store.Querier, memoryID int64) (names string, ok bool) {
	t.Helper()
	r, ok, err := store.SearchRowByID(context.Background(), q, memoryID)
	if err != nil {
		t.Fatal(err)
	}
	return r.TagNames.V, ok
}

// tableCounts counts the rows of every table a memory's store writes.
func tableCounts(t *testing.T, q store.Querier) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"memories", "media", "web_clippings", "tags", "children", "memory_tag", "child_memory",
		"memories_fts", "jobs"} {
		out[table] = count(t, q, "SELECT count(*) FROM "+table)
	}
	return out
}

// mediaFiles lists the files under the data folder's media/.
func mediaFiles(t *testing.T, a *testkit.App) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(a.Data.FS(), "media", func(p string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p == "media" {
			return fs.SkipDir
		}
		if err != nil {
			return err
		}
		if !e.IsDir() {
			out = append(out, strings.TrimPrefix(p, "media/"))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// spool writes data as a request's spooled file part, as web's spool does,
// and returns its path under the data root.
func spool(t *testing.T, a *testkit.App, name string, data []byte) string {
	t.Helper()
	dir := a.SpoolDir() + "/test"
	if err := a.Data.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := dir + "/" + name
	if err := a.Data.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// exists reports whether path exists under the data root.
func exists(t *testing.T, a *testkit.App, path string) bool {
	t.Helper()
	_, err := a.Data.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// completedUpload writes a completed upload session of userID.
func completedUpload(t *testing.T, a *testkit.App, id string, userID int64, mime, path string) {
	t.Helper()
	stamp := store.NewText(store.FormatTime(a.Clock().Now()))
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.ImportUploadSession(ctx, tx, store.UploadSession{ID: id, UserID: userID, OriginalFilename: "clip.bin",
			MimeType: mime, TotalSize: 4096, TotalChunks: 1, ReceivedChunks: 1, ReceivedChunkIndices: "[0]",
			Path: store.NewText(path), CompletedAt: stamp, CreatedAt: stamp, UpdatedAt: stamp})
	})
}

// cardOf is the feed card of memory id on page 1.
func cardOf(t *testing.T, a *testkit.App, id int64) memories.Card {
	t.Helper()
	page, err := memories.Feed(context.Background(), a.Store.Read(), 1, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range page.Cards {
		if c.Memory.ID == id {
			return c
		}
	}
	t.Fatalf("memory %d is not on the first feed page", id)
	return memories.Card{}
}
