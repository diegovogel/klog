package web_test

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
)

// The web test of TagRestoreReindexTest (D21); the others are in
// internal/memories. PHP asserts through SearchService (phase 7); this
// matches the index as it does (ftsMatch).
func TestTagRestoreReindex_RestoringATrashedTag_ReindexesTheTagSOtherMemoriesWhenPOSTMemoriesRestoresItFromNewTags(t *testing.T) {
	a, cl, _ := storeApp(t)
	planting := a.CreateMemory(t)
	ctx := context.Background()
	err := a.Store.Write(ctx, func(tx *store.Tx) error {
		if err := memories.AttachTagNames(tx.Context(), tx, planting.ID, []string{"garden"}, a.Clock().Now()); err != nil {
			return err
		}
		tag, _, err := store.TagBySlugWithTrashed(tx.Context(), tx, "garden")
		if err != nil {
			return err
		}
		return store.SoftDeleteTag(tx.Context(), tx, tag.ID, a.Clock().Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(ftsMatch(t, a, "garden"), planting.ID) {
		t.Fatal("the memory is found by the trashed tag's name")
	}

	cl.Post("/memories", url.Values{"title": {"Weeding"}, "memory_date": {storeDate}, "new_tags[]": {"garden"}}).RedirectsTo("/")
	ids := queryStrings(t, a, `SELECT id FROM memories WHERE title = 'Weeding'`)
	if len(ids) != 1 {
		t.Fatalf("%d Weeding memories, want 1", len(ids))
	}
	var weeding int64
	fmt.Sscan(ids[0], &weeding)

	if got := ftsMatch(t, a, "garden"); !slices.Equal(got, []int64{planting.ID, weeding}) {
		t.Errorf("garden finds %v, want [%d %d]", got, planting.ID, weeding)
	}
}
