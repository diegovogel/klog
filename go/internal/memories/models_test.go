package memories_test

import (
	"context"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of ChildModelTest, MemoryModelTest and TagModelTest.

func findOrCreateChild(t *testing.T, a *testkit.App, name string) store.Child {
	t.Helper()
	var c store.Child
	write(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		c, err = memories.FindOrCreateChild(ctx, tx, name, a.Clock().Now())
		return err
	})
	return c
}

func findOrCreateTag(t *testing.T, a *testkit.App, name string) store.Tag {
	t.Helper()
	var tag store.Tag
	write(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		tag, err = memories.FindOrCreateTag(ctx, tx, name, a.Clock().Now())
		return err
	})
	return tag
}

func syncTagNames(t *testing.T, a *testkit.App, memoryID int64, names ...string) {
	t.Helper()
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return memories.SyncTagNames(ctx, tx, memoryID, names, a.Clock().Now())
	})
}

func attachTagNames(t *testing.T, a *testkit.App, memoryID int64, names ...string) {
	t.Helper()
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return memories.AttachTagNames(ctx, tx, memoryID, names, a.Clock().Now())
	})
}

func memoryTagIDs(t *testing.T, a *testkit.App, memoryID int64) []int64 {
	t.Helper()
	got, err := store.MemoryTagIDs(context.Background(), a.Store.Read(), memoryID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestChildModel_CreatesAChildWithAName(t *testing.T) {
	a := testkit.New(t)
	child := findOrCreateChild(t, a, "Emma")
	stored, ok, err := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Emma")
	if err != nil || !ok || child.Name != "Emma" || stored.ID != child.ID || stored.Name != "Emma" {
		t.Fatalf("child %+v, stored %+v (found %v, %v)", child, stored, ok, err)
	}
}

func TestChildModel_EnforcesUniqueNames(t *testing.T) {
	a := testkit.New(t)
	a.CreateChild(t, "Liam", false)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.CreateChild(tx.Context(), tx, "Liam", a.Clock().Now())
		return err
	})
	if err == nil || !a.Store.IsUnique(err) {
		t.Fatalf("a second child named Liam: %v, want a unique-index error", err)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM children`); n != 1 {
		t.Errorf("%d children", n)
	}
}

func TestChildModel_FindsOrCreatesAChildByName(t *testing.T) {
	a := testkit.New(t)
	first := findOrCreateChild(t, a, "Sophie")
	second := findOrCreateChild(t, a, "Sophie")
	if first.ID != second.ID {
		t.Errorf("ids %d and %d", first.ID, second.ID)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM children WHERE deleted_at IS NULL`); n != 1 {
		t.Errorf("%d children", n)
	}
	// The match is exact: another case is another child, as in PHP.
	if other := findOrCreateChild(t, a, "sophie"); other.ID == first.ID {
		t.Error(`"sophie" found "Sophie"`)
	}
}

func TestChildModel_TrimsWhitespaceWhenFindingOrCreating(t *testing.T) {
	a := testkit.New(t)
	child := findOrCreateChild(t, a, " \t Noah \n\x00")
	if child.Name != "Noah" {
		t.Errorf("name %q", child.Name)
	}
	if again := findOrCreateChild(t, a, "Noah "); again.ID != child.ID {
		t.Errorf(`"Noah " made child %d, not %d`, again.ID, child.ID)
	}
	if _, ok, _ := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Noah"); !ok {
		t.Error("no child stored as Noah")
	}
}

func TestChildModel_BelongsToManyMemories(t *testing.T) {
	a := testkit.New(t)
	child := a.CreateChild(t, "Ava", false)
	var want []int64
	for range 3 {
		m := a.CreateMemory(t)
		write(t, a, func(ctx context.Context, tx *store.Tx) error {
			return store.AttachChildren(ctx, tx, m.ID, []int64{child.ID}, a.Clock().Now())
		})
		want = append(want, m.ID)
	}
	got, err := store.ChildMemoryIDs(context.Background(), a.Store.Read(), child.ID)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("memories of the child: %v, %v; want %v", got, err, want)
	}
}

func TestChildModel_SupportsSoftDeletes(t *testing.T) {
	a := testkit.New(t)
	child := a.CreateChild(t, "Mia", false)
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteChild(ctx, tx, child.ID, a.Clock().Now())
	})
	live, err := store.ChildrenByName(context.Background(), a.Store.Read())
	if err != nil || len(live) != 0 {
		t.Errorf("live children %v, %v", live, err)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM children`); n != 1 {
		t.Errorf("%d children with the trashed", n)
	}
}

func TestChildModel_RestoresASoftDeletedChildWhenFindingOrCreatingByName(t *testing.T) {
	a := testkit.New(t)
	child := a.CreateChild(t, "Emma", true)
	if live, _ := store.ChildrenByName(context.Background(), a.Store.Read()); len(live) != 0 {
		t.Fatalf("live children %v", live)
	}
	a.Clock().Advance(60_000_000_000)
	restored := findOrCreateChild(t, a, "Emma")
	stored, _, err := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Emma")
	if err != nil || restored.ID != child.ID || restored.DeletedAt.Valid || stored.DeletedAt.Valid {
		t.Fatalf("restored %+v, stored %+v, %v", restored, stored, err)
	}
	if want := store.FormatTime(a.Clock().Now()); stored.UpdatedAt.V != want || restored.UpdatedAt.V != want {
		t.Errorf("updated_at %q (returned %q), want %q", stored.UpdatedAt.V, restored.UpdatedAt.V, want)
	}
	if live, _ := store.ChildrenByName(context.Background(), a.Store.Read()); len(live) != 1 {
		t.Errorf("live children %v", live)
	}
}

func TestMemoryModel_ShouldHaveManyMediaItems(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	for range 3 {
		a.CreateMedia(t, store.MediableMemory, m.ID)
	}
	if c := cardOf(t, a, m.ID); len(c.Images) != 3 {
		t.Errorf("%d media", len(c.Images))
	}
}

func TestMemoryModel_BelongsToAUser(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "owner@example.test", store.RoleMember, testkit.Name("Owner"))
	a.CreateUser(t, "other@example.test", store.RoleMember)
	m := a.CreateMemory(t, testkit.Author(user.ID))
	c := cardOf(t, a, m.ID)
	if m.UserID != user.ID || c.Author != "Owner" || !c.ShowAuthor {
		t.Errorf("memory user %d, card author %q (shown %v); want user %d, Owner", m.UserID, c.Author, c.ShowAuthor, user.ID)
	}
}

// typesOf is the card's types of memory id, as the feed derives them.
func typesOf(t *testing.T, a *testkit.App, id int64) []string { return cardOf(t, a, id).Types }

func TestMemoryModel_DerivedTypes_ShouldReturnEmptyArrayWhenNoContentMediaOrWebClippingsExist(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	if got := typesOf(t, a, m.ID); got == nil || len(got) != 0 {
		t.Errorf("types %#v, want []", got)
	}
	// "" and "0" are falsy, as PHP's empty() has them.
	for _, content := range []string{"", "0"} {
		m := a.CreateMemory(t, testkit.Content(content))
		if got := typesOf(t, a, m.ID); len(got) != 0 {
			t.Errorf("content %q: types %v", content, got)
		}
	}
}

func TestMemoryModel_DerivedTypes_ShouldIncludeTextWhenMemoryHasContent(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Content("Some text content"))
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"text"}) {
		t.Errorf("types %v", got)
	}
}

func TestMemoryModel_DerivedTypes_ShouldIncludePhotoWhenMemoryHasImageMedia(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"photo"}) {
		t.Errorf("types %v", got)
	}
}

func TestMemoryModel_DerivedTypes_ShouldIncludeVideoWhenMemoryHasVideoMedia(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo())
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"video"}) {
		t.Errorf("types %v", got)
	}
}

func TestMemoryModel_DerivedTypes_ShouldIncludeAudioWhenMemoryHasAudioMedia(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaAudio())
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"audio"}) {
		t.Errorf("types %v", got)
	}
}

func TestMemoryModel_DerivedTypes_ShouldIncludeWebclipWhenMemoryHasWebClippings(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateClipping(t, m.ID, "https://example.com/")
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"webclip"}) {
		t.Errorf("types %v", got)
	}
	// A trashed clipping is not one.
	other := a.CreateMemory(t)
	a.CreateClipping(t, other.ID, "https://example.com/", testkit.ClippingTrashed())
	if got := typesOf(t, a, other.ID); len(got) != 0 {
		t.Errorf("trashed clipping: types %v", got)
	}
}

func TestMemoryModel_DerivedTypes_ShouldIncludeMultipleTypesWhenMemoryHasContentMediaAndWebClippings(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Content("Some text"))
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo())
	a.CreateClipping(t, m.ID, "https://example.com/")
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"text", "webclip", "photo", "video"}) {
		t.Errorf("types %v", got)
	}
}

func TestMemoryModel_DerivedTypes_ShouldNotDuplicateTypesWhenMultipleMediaOfSameTypeExist(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaImage())
	if got := typesOf(t, a, m.ID); !slices.Equal(got, []string{"photo"}) {
		t.Errorf("types %v", got)
	}
}

func TestMemoryModel_ShouldHaveManyWebClippings(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	for i := range 3 {
		a.CreateClipping(t, m.ID, "https://example.com/"+string(rune('a'+i)))
	}
	if c := cardOf(t, a, m.ID); len(c.Clippings) != 3 {
		t.Errorf("%d clippings", len(c.Clippings))
	}
}

func TestMemoryModel_ShouldHaveManyTags(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	syncTagNames(t, a, m.ID, "tag1", "tag2")
	if got := memoryTagIDs(t, a, m.ID); len(got) != 2 {
		t.Errorf("tags %v", got)
	}
	if names, _ := tagNames(t, a.Store.Read(), m.ID); names != "tag1 tag2" {
		t.Errorf("search row tag names %q", names)
	}
}

func TestMemoryModel_SyncTagNamesMethod_ShouldCreateNewTagsIfTheyDoNotExist(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 0 {
		t.Fatalf("%d tags before", n)
	}
	syncTagNames(t, a, m.ID, "tag1", "tag2", "tag3")
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 3 {
		t.Errorf("%d tags", n)
	}
}

func TestMemoryModel_SyncTagNamesMethod_ShouldAssociateExistingTagsWithoutCreatingNewOnes(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	tag1 := findOrCreateTag(t, a, "tag1")
	tag2 := findOrCreateTag(t, a, "tag2")
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 2 {
		t.Fatalf("%d tags", n)
	}
	syncTagNames(t, a, m.ID, "tag1", "tag2")
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 2 {
		t.Errorf("%d tags after the sync", n)
	}
	if got := memoryTagIDs(t, a, m.ID); !slices.Equal(got, []int64{tag1.ID, tag2.ID}) {
		t.Errorf("tags %v, want %v", got, []int64{tag1.ID, tag2.ID})
	}
}

func TestMemoryModel_SyncTagNamesMethod_ShouldRemoveTagsNotIncludedInSyncList(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	tag1 := findOrCreateTag(t, a, "tag1")
	tag2 := findOrCreateTag(t, a, "tag2")
	syncTagNames(t, a, m.ID, tag1.Name, tag2.Name)
	if got := memoryTagIDs(t, a, m.ID); len(got) != 2 {
		t.Fatalf("tags %v", got)
	}
	syncTagNames(t, a, m.ID, tag1.Name)
	if got := memoryTagIDs(t, a, m.ID); !slices.Equal(got, []int64{tag1.ID}) {
		t.Errorf("tags %v", got)
	}
	if names, _ := tagNames(t, a.Store.Read(), m.ID); names != "tag1" {
		t.Errorf("search row tag names %q", names)
	}
}

func TestMemoryModel_AttachTagNamesMethod_ShouldCreateNewTagsIfTheyDoNotExist(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 0 {
		t.Fatalf("%d tags before", n)
	}
	attachTagNames(t, a, m.ID, "tag1", "tag2")
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 2 {
		t.Errorf("%d tags", n)
	}
}

func TestMemoryModel_AttachTagNamesMethod_ShouldAssociateExistingTagsWithoutCreatingNewOnes(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	tag1 := findOrCreateTag(t, a, "tag1")
	tag2 := findOrCreateTag(t, a, "tag2")
	if got := memoryTagIDs(t, a, m.ID); len(got) != 0 {
		t.Fatalf("tags %v", got)
	}
	attachTagNames(t, a, m.ID, tag1.Name, tag2.Name)
	if got := memoryTagIDs(t, a, m.ID); !slices.Equal(got, []int64{tag1.ID, tag2.ID}) {
		t.Errorf("tags %v", got)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 2 {
		t.Errorf("%d tags", n)
	}
}

// TestAttachTagNames_DropsFalsyAndLooseRepeats: names are trimmed, "" and
// "0" dropped, and repeats removed the way Collection::unique compares
// (numeric strings as numbers), before any tag is made.
func TestAttachTagNames_DropsFalsyAndLooseRepeats(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	attachTagNames(t, a, m.ID, " ", "0", " 0 ", "", "10", "1e1", "10.0", " 10 ", "sun", "Sun ", "9223372036854775808",
		"9223372036854775809", "1e999", "2e999")
	var names []string
	rows, err := a.Store.Read().QueryContext(context.Background(), `SELECT name FROM tags ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	// "Sun" is another name but the same slug, so the tag "sun" is reused.
	want := []string{"10", "sun", "9223372036854775808", "9223372036854775809", "1e999", "2e999"}
	if !slices.Equal(names, want) {
		t.Errorf("tags %q, want %q", names, want)
	}
	if got := memoryTagIDs(t, a, m.ID); len(got) != len(want) {
		t.Errorf("memory tags %v", got)
	}
}

func TestTagModel_ShouldBeTiedToManyMemories(t *testing.T) {
	a := testkit.New(t)
	tag := a.CreateTag(t, "Family", "family", false)
	var want []int64
	for range 3 {
		m := a.CreateMemory(t)
		syncTagNames(t, a, m.ID, tag.Name)
		want = append(want, m.ID)
	}
	got, err := store.TagMemoryIDs(context.Background(), a.Store.Read(), tag.ID)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("memories of the tag: %v, %v; want %v", got, err, want)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM tags`); n != 1 {
		t.Errorf("%d tags", n)
	}
}

// TestFindOrCreateTag_TrimsTheName: the tag is stored, and found, by the
// trimmed name, as Tag::findOrCreateByName trims first.
func TestFindOrCreateTag_TrimsTheName(t *testing.T) {
	a := testkit.New(t)
	tag := findOrCreateTag(t, a, " \tGarden \n")
	if tag.Name != "Garden" || tag.Slug != "garden" {
		t.Errorf("tag %+v", tag)
	}
	if stored, _, _ := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "garden"); stored.Name != "Garden" {
		t.Errorf("stored name %q", stored.Name)
	}
}
