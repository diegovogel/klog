package store_test

import (
	"context"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestWebClippingModel_ShouldBelongToAMemory(t *testing.T) {
	a := testkit.New(t)
	a.CreateMemory(t)
	memory := a.CreateMemory(t)
	c := a.CreateClipping(t, memory.ID, "http://example.com/")
	if c.MemoryID != memory.ID {
		t.Errorf("memory_id %d, want %d", c.MemoryID, memory.ID)
	}
}

func TestWebClippingModel_ShouldHaveAScreenshot(t *testing.T) {
	a := testkit.New(t)
	memory := a.CreateMemory(t)
	c := a.CreateClipping(t, memory.ID, "http://example.com/")
	shot := a.CreateMedia(t, store.MediableWebClipping, c.ID)
	d, err := store.LoadCardData(context.Background(), a.Store.Read(), []store.Memory{memory})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Screenshots[c.ID]; got.ID != shot.ID {
		t.Errorf("screenshot %d, want %d", got.ID, shot.ID)
	}
}

// The clippings the content fetch takes: no content at all, fewer than 14
// tries, not trashed, oldest first.
func TestClippingsNeedingContent(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	memory := a.CreateMemory(t)
	add := func(url string, opts ...testkit.ClippingOption) int64 {
		return a.CreateClipping(t, memory.ID, url, opts...).ID
	}
	first := add("http://example.com/1")
	add("http://example.com/done", testkit.ClippingContent(""))
	add("http://example.com/trashed", testkit.ClippingTrashed())
	tired := add("http://example.com/tired")
	last := add("http://example.com/2")
	setAttempts := func(id int64, n int) {
		for range n {
			if err := a.Store.Write(ctx, func(tx *store.Tx) error {
				return store.IncrementFetchAttempts(tx.Context(), tx, id, a.Clock().Now())
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	setAttempts(tired, 14)
	setAttempts(last, 13)
	for _, c := range []struct {
		limit int64
		want  []int64
	}{{-1, []int64{first, last}}, {0, []int64{first, last}}, {1, []int64{first}}, {5, []int64{first, last}}} {
		list, err := store.ClippingsNeedingContent(ctx, a.Store.Read(), c.limit)
		if err != nil {
			t.Fatal(err)
		}
		var got []int64
		for _, p := range list {
			got = append(got, p.ID)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("limit %d: %v, want %v", c.limit, got, c.want)
		}
	}
	if n, err := store.CountClippingsNeedingContent(ctx, a.Store.Read()); err != nil || n != 2 {
		t.Errorf("count %d, %v", n, err)
	}
}
