package memories_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of TagRestoreReindexTest (D21). PHP asserts through SearchService
// (phase 7); these read the search row and match it the way SearchService
// does (searchIDs).

// memoryIndexedWhileGardenTrashed tags a memory "garden", then trashes the
// tag by hand (no route trashes one), which leaves the memory's search row
// without the name.
func memoryIndexedWhileGardenTrashed(t *testing.T, a *testkit.App) (store.Memory, store.Tag) {
	t.Helper()
	m := a.CreateMemory(t, testkit.Title("Planting day"))
	attachTagNames(t, a, m.ID, "garden")
	tag, ok, err := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "garden")
	if err != nil || !ok {
		t.Fatalf("tag garden: %v (found %v)", err, ok)
	}
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteTag(ctx, tx, tag.ID, a.Clock().Now())
	})
	if names, ok := tagNames(t, a.Store.Read(), m.ID); !ok || names != "" {
		t.Fatalf("search row of the memory after trashing the tag: %q (found %v)", names, ok)
	}
	if slices.Contains(searchIDs(t, a.Store.Read(), "garden"), m.ID) {
		t.Fatal("the memory is found by the trashed tag's name")
	}
	return m, tag
}

func TestTagRestoreReindex_RestoringATrashedTag_ReindexesTheTagSOtherMemoriesWhenFindOrCreateByNameRestoresIt(t *testing.T) {
	a := testkit.New(t)
	m, tag := memoryIndexedWhileGardenTrashed(t, a)
	restored := findOrCreateTag(t, a, "Garden")
	if restored.ID != tag.ID || restored.DeletedAt.Valid {
		t.Errorf("restored %+v, want tag %d live", restored, tag.ID)
	}
	if stored, _, _ := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "garden"); stored.DeletedAt.Valid {
		t.Error("the stored tag is still trashed")
	}
	if names, _ := tagNames(t, a.Store.Read(), m.ID); names != "garden" {
		t.Errorf("tag_names %q", names)
	}
	if !slices.Contains(searchIDs(t, a.Store.Read(), "garden"), m.ID) {
		t.Error("the memory is not found by garden")
	}
}

func TestTagRestoreReindex_RestoringATrashedTag_ReindexesTheTagSOtherMemoriesWhenTheTagIsRestoredDirectly(t *testing.T) {
	a := testkit.New(t)
	m, tag := memoryIndexedWhileGardenTrashed(t, a)
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.RestoreTag(ctx, tx, tag.ID, a.Clock().Now())
	})
	if names, _ := tagNames(t, a.Store.Read(), m.ID); names != "garden" {
		t.Errorf("tag_names %q", names)
	}
	if !slices.Contains(searchIDs(t, a.Store.Read(), "garden"), m.ID) {
		t.Error("the memory is not found by garden")
	}
}

func TestTagRestoreReindex_RestoringATrashedTag_RollsBackTheRestoreAndTheReindexWithTheCallerSTransaction(t *testing.T) {
	a := testkit.New(t)
	m, _ := memoryIndexedWhileGardenTrashed(t, a)
	rollback := errors.New("rollback")
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		if _, err := memories.FindOrCreateTag(tx.Context(), tx, "garden", a.Clock().Now()); err != nil {
			return err
		}
		if names, _ := tagNames(t, tx, m.ID); names != "garden" {
			t.Errorf("inside the transaction: tag_names %q", names)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if tag, _, _ := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "garden"); !tag.DeletedAt.Valid {
		t.Error("the tag was restored")
	}
	if names, _ := tagNames(t, a.Store.Read(), m.ID); names != "" {
		t.Errorf("tag_names %q after the rollback", names)
	}
	if slices.Contains(searchIDs(t, a.Store.Read(), "garden"), m.ID) {
		t.Error("the memory is found by garden after the rollback")
	}
}

func TestTagRestoreReindex_RestoringATrashedTag_DoesNotReindexTrashedMemories(t *testing.T) {
	a := testkit.New(t)
	live, tag := memoryIndexedWhileGardenTrashed(t, a)
	trashed := a.CreateMemory(t, testkit.Title("Old plot"))
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		if err := store.AttachTags(ctx, tx, trashed.ID, []int64{tag.ID}, a.Clock().Now()); err != nil {
			return err
		}
		return store.SoftDeleteMemory(ctx, tx, trashed.ID, a.Clock().Now())
	})
	if _, ok := tagNames(t, a.Store.Read(), trashed.ID); ok {
		t.Fatal("the trashed memory has a search row")
	}
	findOrCreateTag(t, a, "garden")
	if _, ok := tagNames(t, a.Store.Read(), trashed.ID); ok {
		t.Error("the restore indexed the trashed memory")
	}
	if !slices.Contains(searchIDs(t, a.Store.Read(), "garden"), live.ID) {
		t.Error("the live memory is not found by garden")
	}
}

func TestTagRestoreReindex_RestoringATrashedTag_DoesNotReindexOtherMemoriesWhenTheTagWasNeverTrashed(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Planting day"))
	attachTagNames(t, a, m.ID, "garden")
	var ftsStatements atomic.Int64
	ctx := store.ObserveStatements(context.Background(), func(q string) {
		if strings.Contains(q, "memories_fts") {
			ftsStatements.Add(1)
		}
	})
	err := a.Store.Write(ctx, func(tx *store.Tx) error {
		_, err := memories.FindOrCreateTag(tx.Context(), tx, "garden", a.Clock().Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := ftsStatements.Load(); n != 0 {
		t.Errorf("%d statements on memories_fts", n)
	}
}

// TestMemoryCardAuthorEagerLoading_DoesNotFireAPerCardUserCountQueryOnTheFeed:
// a page of cards by several authors counts the users once (PHP's
// User::multipleExist cache; Go's LoadCardData).
func TestMemoryCardAuthorEagerLoading_DoesNotFireAPerCardUserCountQueryOnTheFeed(t *testing.T) {
	a := testkit.New(t)
	for i := range 3 {
		author := a.CreateUser(t, "author"+string(rune('a'+i))+"@example.test", store.RoleMember)
		for range 3 {
			a.CreateMemory(t, testkit.Author(author.ID))
		}
	}
	var userCounts, statements int
	ctx := store.ObserveStatements(context.Background(), func(q string) {
		statements++
		if lower := strings.ToLower(q); strings.Contains(lower, "count(*)") && strings.Contains(lower, "users") {
			userCounts++
		}
	})
	page, err := memories.Feed(ctx, a.Store.Read(), 1, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Cards) != 9 || statements == 0 {
		t.Fatalf("%d cards, %d statements", len(page.Cards), statements)
	}
	if userCounts != 1 {
		t.Errorf("%d user count statements, want 1", userCounts)
	}
	for _, c := range page.Cards {
		if !c.ShowAuthor || !strings.HasPrefix(c.Author, "Test User") {
			t.Errorf("memory %d: author %q (shown %v)", c.Memory.ID, c.Author, c.ShowAuthor)
		}
	}
}
