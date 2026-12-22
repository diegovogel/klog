package store_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func searchPage(t *testing.T, a *testkit.App, f store.SearchFilters, page int) ([]int64, int) {
	t.Helper()
	rows, total, err := store.SearchPage(context.Background(), a.Store.Read(), f, 10, page)
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, m := range rows {
		ids = append(ids, m.ID)
	}
	return ids, total
}

// TestSearchPage_TieOrder: equal dates by id descending, as the feed; equal
// ranks by id ascending, the order PHP's plan gives for ORDER BY rank.
func TestSearchPage_TieOrder(t *testing.T) {
	a := testkit.New(t)
	var want []int64
	for range 3 {
		want = append(want, a.CreateMemory(t, testkit.Title("same words"), testkit.MemoryDate("2026-01-01 00:00:00")).ID)
	}
	if got, _ := searchPage(t, a, store.SearchFilters{Match: "same*"}, 1); !slices.Equal(got, want) {
		t.Errorf("by rank: %v, want %v", got, want)
	}
	slices.Reverse(want)
	if got, _ := searchPage(t, a, store.SearchFilters{}, 1); !slices.Equal(got, want) {
		t.Errorf("by date: %v, want %v", got, want)
	}
}

// TestSearchPage_Plan: without text the page walks the date index, as the
// feed does; with text FTS5 drives and each match is read by its id. The
// webclip filter reads web_clippings once, not once per match.
func TestSearchPage_Plan(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("word"))
	a.CreateClipping(t, m.ID, "https://example.com/word")
	for _, c := range []struct {
		f    store.SearchFilters
		want []string
	}{
		{store.SearchFilters{}, []string{"USING INDEX memories_memory_date_index"}},
		{store.SearchFilters{Match: "word*"}, []string{"VIRTUAL TABLE INDEX", "USING INTEGER PRIMARY KEY"}},
		{store.SearchFilters{Match: "word*", Types: []string{"webclip"}}, []string{"VIRTUAL TABLE INDEX", "LIST SUBQUERY"}},
	} {
		var statements []string
		ctx := store.ObserveStatements(context.Background(), func(q string) { statements = append(statements, q) })
		if _, _, err := store.SearchPage(ctx, a.Store.Read(), c.f, 10, 1); err != nil || len(statements) != 2 {
			t.Fatalf("%+v: %d statements, %v", c.f, len(statements), err)
		}
		args := []any{10, 0}
		if c.f.Match != "" {
			args = append([]any{c.f.Match}, args...)
		}
		rows, err := a.Store.Read().QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+statements[1], args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(strings.Join(plan, "\n"), w) {
				t.Errorf("%+v: plan %q, want %q in it", c.f, plan, w)
			}
		}
	}
}

// TestSearchPage_Overflow: as the feed (D66), a page whose offset overflows
// is an error only when something matches, and no page query runs.
func TestSearchPage_Overflow(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t, testkit.Title("word"))
	var statements []string
	ctx := store.ObserveStatements(context.Background(), func(q string) { statements = append(statements, q) })

	rows, total, err := store.SearchPage(ctx, a.Store.Read(), store.SearchFilters{Match: "nothing*"}, 10, math.MaxInt64)
	if err != nil || total != 0 || rows != nil || len(statements) != 1 {
		t.Errorf("no match: %d rows of %d, %v, %d statements", len(rows), total, err, len(statements))
	}
	for _, f := range []store.SearchFilters{{}, {Match: "word*"}} {
		statements = nil
		_, _, err := store.SearchPage(ctx, a.Store.Read(), f, 10, math.MaxInt64)
		if !errors.Is(err, store.ErrPageOverflow) || len(statements) != 1 {
			t.Errorf("%+v: %v after %d statements, want ErrPageOverflow after the count", f, err, len(statements))
		}
	}
	if got, total := searchPage(t, a, store.SearchFilters{}, 2); total != 1 || len(got) != 0 {
		t.Errorf("past the end: %v of %d", got, total)
	}
}

// TestSearchPage_TypesIgnoreScreenshots: a media type filter reads the
// memory's own media, not the screenshots of the clipping with its id.
func TestSearchPage_TypesIgnoreScreenshots(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	for kind, media := range map[string]testkit.MediaOption{
		"photo": testkit.MediaImage(), "video": testkit.MediaVideo(), "audio": testkit.MediaAudio(),
	} {
		a.CreateMedia(t, store.MediableWebClipping, m.ID, media)
		if got, _ := searchPage(t, a, store.SearchFilters{Types: []string{kind}}, 1); len(got) != 0 {
			t.Errorf("%s finds %v by a screenshot", kind, got)
		}
	}
}
