package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// driftFixture builds two indexed memories: 1 with a tag, a clipping and
// content, 2 plain.
func driftFixture(t *testing.T) *testkit.App {
	a := testkit.New(t)
	testkit.AllowStaleIndex(t)
	one := a.CreateMemory(t, testkit.Title("One"), testkit.Content("<p>Hello</p>"), testkit.TagPairs("sun", "sun"))
	a.CreateClipping(t, one.ID, "https://example.com/")
	a.CreateMemory(t, testkit.Title("Two"))
	if err := store.CheckSearchIndex(context.Background(), a.Store.Read()); err != nil {
		t.Fatalf("before any drift: %v", err)
	}
	return a
}

func TestCheckSearchIndex_FindsEveryKindOfDrift(t *testing.T) {
	for _, c := range []struct {
		name, drift, want string
	}{
		{"missing row", `DELETE FROM memories_fts WHERE rowid = 2`, "memory 2 has no search row"},
		{"extra row", `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (99, '', '', '', '')`,
			"search row 99 belongs to no live memory"},
		{"stale title", `UPDATE memories SET title = 'Uno' WHERE id = 1`, `memory 1: title is "One", want "Uno"`},
		{"stale content", `UPDATE memories SET content = '<p>Hi &amp; bye</p>' WHERE id = 1`, `memory 1: content is "Hello", want "Hi & bye"`},
		{"stale tag name", `UPDATE tags SET name = 'moon' WHERE id = 1`, `memory 1: tag_names is "sun", want "moon"`},
		{"trashed tag", `UPDATE tags SET deleted_at = '2026-01-15 12:00:00' WHERE id = 1`, `memory 1: tag_names is "sun", want ""`},
		{"stale clipping", `UPDATE web_clippings SET url = 'https://example.org/' WHERE id = 1`,
			`memory 1: clipping_urls is "https://example.com/", want "https://example.org/"`},
		{"row of a trashed memory", `UPDATE memories SET deleted_at = '2026-01-15 12:00:00' WHERE id = 2`,
			"search row 2 belongs to no live memory"},
		{"NULL column", `UPDATE memories_fts SET title = NULL WHERE rowid = 2`, `memory 2: title is NULL, want "Two"`},
		{"two problems", `UPDATE memories SET title = 'x'`, `memory 1: title is "One", want "x" (and 1 more)`},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := driftFixture(t)
			appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
				_, err := tx.ExecContext(ctx, c.drift)
				return err
			})
			err := store.CheckSearchIndex(context.Background(), a.Store.Read())
			if err == nil || !strings.HasSuffix(err.Error(), c.want) {
				t.Errorf("CheckSearchIndex: %v, want an error ending %q", err, c.want)
			}
		})
	}
}

func TestRebuildSearchIndex_MatchesCheck(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	one := a.CreateMemory(t, testkit.Content("<p>a&nbsp;b</p>"), testkit.TagPairs("b", "b", "a", "a", "gone", "gone"))
	a.CreateClipping(t, one.ID, "https://example.com/2")
	a.CreateClipping(t, one.ID, "https://example.com/x", testkit.ClippingTrashed())
	a.CreateClipping(t, one.ID, "https://example.com/1")
	a.CreateMemory(t, testkit.Trashed())
	three := a.CreateMemory(t, testkit.Title(""))
	gone, _, err := store.TagBySlugWithTrashed(ctx, a.Store.Read(), "gone")
	if err != nil {
		t.Fatal(err)
	}
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteTag(ctx, tx, gone.ID, a.Clock().Now())
	})
	before := map[int64]store.SearchRow{}
	for _, id := range []int64{one.ID, three.ID} {
		before[id], _ = searchRowOf(t, a.Store.Read(), id)
	}

	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (2, 'x', 'x', 'x', 'x'), (77, '', '', '', '')`)
		return err
	})
	if store.CheckSearchIndex(ctx, a.Store.Read()) == nil {
		t.Fatal("the corrupted index passes the check")
	}
	var n int
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		n, err = store.RebuildSearchIndex(ctx, tx)
		return err
	})
	if n != 2 {
		t.Errorf("rebuilt %d rows, want 2", n)
	}
	if err := store.CheckSearchIndex(ctx, a.Store.Read()); err != nil {
		t.Error(err)
	}
	// The rebuild writes what the mutators wrote.
	for id, want := range before {
		if got, _ := searchRowOf(t, a.Store.Read(), id); got != want {
			t.Errorf("memory %d: rebuilt %+v, the mutators wrote %+v", id, got, want)
		}
	}
	wantSearchRow(t, a.Store.Read(), one.ID, "Test Memory", "a b", "b a", "https://example.com/2 https://example.com/1")
	if c := count(t, a.Store.Read(), `SELECT count(*) FROM memories_fts`); c != 2 {
		t.Errorf("%d rows after the rebuild", c)
	}
}

// ftsRows counts memories_fts rows.
func ftsRows(t *testing.T, a *testkit.App) int {
	t.Helper()
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM memories_fts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// wantRow checks the memory's search row, column by column.
func wantRow(t *testing.T, a *testkit.App, id int64, title, content, tags, urls string) {
	t.Helper()
	r, ok := searchRowOf(t, a.Store.Read(), id)
	if got := [4]string{r.Title.V, r.Content.V, r.TagNames.V, r.ClippingURLs.V}; !ok || got != [4]string{title, content, tags, urls} {
		t.Errorf("row %d (found %v): %q, want %q", id, ok, got, [4]string{title, content, tags, urls})
	}
}

// rename changes a title behind the index's back, then runs a writer that
// reindexes: Go has no memory edit yet.
func rename(t *testing.T, a *testkit.App, id int64, title string) {
	t.Helper()
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE memories SET title = ? WHERE id = ?`, title, id); err != nil {
			return err
		}
		return store.AttachTags(ctx, tx, id, nil, a.Clock().Now())
	})
}

func TestSearchIndexer_Index_InsertsAnFtsRowMirroringTheMemory(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Dinner at the diner"), testkit.Content("<p>We had <strong>pancakes</strong>.</p>"))
	// Indexing again changes nothing.
	rename(t, a, m.ID, "Dinner at the diner")
	wantRow(t, a, m.ID, "Dinner at the diner", "We had pancakes .", "", "")
	if n := ftsRows(t, a); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestSearchIndexer_Index_StoresTagNamesAndClippingUrlsInTheFtsRow(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Trip"), testkit.Tags("vacation", "beach"))
	a.CreateClipping(t, m.ID, "https://example.com/article")
	wantRow(t, a, m.ID, "Trip", "", "vacation beach", "https://example.com/article")
}

func TestSearchIndexer_Index_OverwritesAnExistingRowRatherThanDuplicatingIt(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Original"))
	rename(t, a, m.ID, "Updated")
	wantRow(t, a, m.ID, "Updated", "", "", "")
	if n := ftsRows(t, a); n != 1 {
		t.Errorf("%d rows", n)
	}
}

func TestSearchIndexer_Index_PreservesWordBoundariesWhenStrippingHtmlFromContent(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Boundary test"),
		testkit.Content("<p>Hello<br>world</p><p>paragraph</p><p>one</p><div>foo</div>"))
	wantRow(t, a, m.ID, "Boundary test", "Hello world paragraph one foo", "", "")
}

func TestSearchIndexer_Remove_DeletesTheRowForAMemory(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	if _, ok := searchRowOf(t, a.Store.Read(), m.ID); !ok {
		t.Fatal("the new memory has no row")
	}
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	if _, ok := searchRowOf(t, a.Store.Read(), m.ID); ok {
		t.Error("the row is still there")
	}
}

func TestSearchIndexer_Remove_IsANoOpWhenTheMemoryHasNoRow(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts WHERE rowid = ?`, m.ID); err != nil {
			return err
		}
		return store.SoftDeleteMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	if _, ok := searchRowOf(t, a.Store.Read(), m.ID); ok {
		t.Error("a row appeared")
	}
}

func TestSearchIndexer_Rebuild_ReindexesEveryMemoryFromScratch(t *testing.T) {
	a := testkit.New(t)
	for range 3 {
		a.CreateMemory(t)
	}
	var n int
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM memories_fts`); err != nil {
			return err
		}
		n, err = store.RebuildSearchIndex(ctx, tx)
		return err
	})
	if rows := ftsRows(t, a); n != 3 || rows != 3 {
		t.Errorf("indexed %d, %d rows", n, rows)
	}
}

func TestSearchIndexer_Rebuild_DropsStaleRowsWhenMemoriesHaveBeenDeleted(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t)
	a.CreateMemory(t)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls)
VALUES (9999, 'Orphan', '', '', '')`); err != nil {
			return err
		}
		_, err := store.RebuildSearchIndex(ctx, tx)
		return err
	})
	if _, ok := searchRowOf(t, a.Store.Read(), 9999); ok || ftsRows(t, a) != 2 {
		t.Errorf("orphan still there: %v, %d rows", ok, ftsRows(t, a))
	}
}

func TestSearchIndexer_ObserverIntegration_AutoIndexesOnMemoryCreate(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Auto-indexed"))
	wantRow(t, a, m.ID, "Auto-indexed", "", "", "")
}

func TestSearchIndexer_ObserverIntegration_AutoUpdatesOnMemoryUpdate(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Before"))
	rename(t, a, m.ID, "After")
	wantRow(t, a, m.ID, "After", "", "", "")
}

func TestSearchIndexer_ObserverIntegration_RemovesTheFtsRowOnSoftDelete(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	if _, ok := searchRowOf(t, a.Store.Read(), m.ID); ok {
		t.Error("the row is still there")
	}
}

func TestSearchIndexer_ObserverIntegration_RestoresTheFtsRowWhenASoftDeletedMemoryIsRestored(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Restored"))
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if err := store.SoftDeleteMemory(ctx, tx, m.ID, a.Clock().Now()); err != nil {
			return err
		}
		return store.RestoreMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	wantRow(t, a, m.ID, "Restored", "", "", "")
}
