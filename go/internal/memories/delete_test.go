package memories_test

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// withFile writes a file at the media row's path, as the upload left it.
func withFile(t *testing.T, a *testkit.App, m store.Media) store.Media {
	t.Helper()
	p := "media/" + m.Path
	if err := a.Data.MkdirAll(path.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.WriteFile(p, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestDelete_SoftDeletesTheMemoryAndItsParts: Delete trashes the memory, its
// media and clippings, drops its search row and keeps every file.
func TestDelete_SoftDeletesTheMemoryAndItsParts(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Title("Gone"), testkit.Tags("sun"))
	photo := withFile(t, a, a.CreateMedia(t, store.MediableMemory, m.ID))
	clip := a.CreateClipping(t, m.ID, "https://example.com/")
	shot := withFile(t, a, a.CreateMedia(t, store.MediableWebClipping, clip.ID))
	keep := a.CreateMemory(t)

	if err := memories.Delete(context.Background(), deps(a), m.ID); err != nil {
		t.Fatal(err)
	}
	if got := a.Memory(t, m.ID); !got.DeletedAt.Valid {
		t.Error("the memory is live")
	}
	for _, id := range []int64{photo.ID, shot.ID} {
		if md, _, _ := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), id); !md.DeletedAt.Valid {
			t.Errorf("media %d is live", id)
		}
	}
	if _, ok := tagNames(t, a.Store.Read(), m.ID); ok {
		t.Error("the search row is still there")
	}
	if !exists(t, a, "media/"+photo.Path) || !exists(t, a, "media/"+shot.Path) {
		t.Error("a file was removed")
	}
	if got := a.Memory(t, keep.ID); got.DeletedAt.Valid {
		t.Error("another memory was trashed")
	}
	if err := memories.Delete(context.Background(), deps(a), 9999); !errors.Is(err, store.ErrNoMemory) {
		t.Errorf("a missing memory: %v", err)
	}
}

// TestForceDelete_RemovesFilesAfterCommit: ForceDelete removes the files
// of the rows it deleted, and only those (PHP's leftovers keep theirs);
// when its Write fails, no file is touched.
func TestForceDelete_RemovesFilesAfterCommit(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Tags("sun"), testkit.Children("Emma"))
	photo := withFile(t, a, a.CreateMedia(t, store.MediableMemory, m.ID))
	trashedPhoto := withFile(t, a, a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaTrashed()))
	clip := a.CreateClipping(t, m.ID, "https://example.com/")
	shot := withFile(t, a, a.CreateMedia(t, store.MediableWebClipping, clip.ID))
	secondShot := withFile(t, a, a.CreateMedia(t, store.MediableWebClipping, clip.ID))
	trashedClip := a.CreateClipping(t, m.ID, "https://example.com/old", testkit.ClippingTrashed())
	oldShot := withFile(t, a, a.CreateMedia(t, store.MediableWebClipping, trashedClip.ID))

	// A Write that fails at its commit removes nothing: a deferred foreign
	// key on the memory fails only there, after every delete ran.
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE test_hold (memory_id integer REFERENCES memories (id) DEFERRABLE INITIALLY DEFERRED)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO test_hold VALUES (?)`, m.ID)
		return err
	})
	if _, err := memories.ForceDelete(context.Background(), deps(a), m.ID); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("the delete: %v, want a failed commit", err)
	}
	all := []store.Media{photo, trashedPhoto, shot, secondShot, oldShot}
	for _, md := range all {
		if !exists(t, a, "media/"+md.Path) {
			t.Errorf("media %d: file removed by a rolled-back delete", md.ID)
		}
	}
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TABLE test_hold`)
		return err
	})

	// A file already gone counts as removed.
	if err := a.Data.Remove("media/" + shot.Path); err != nil {
		t.Fatal(err)
	}
	removed, err := memories.ForceDelete(context.Background(), deps(a), m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{photo.Path, shot.Path}; !slices.Equal(removed, want) {
		t.Errorf("removed %q, want %q", removed, want)
	}
	for _, md := range []store.Media{photo, shot} {
		if exists(t, a, "media/"+md.Path) {
			t.Errorf("media %d: the file is still there", md.ID)
		}
	}
	for _, md := range []store.Media{trashedPhoto, secondShot, oldShot} {
		if !exists(t, a, "media/"+md.Path) {
			t.Errorf("media %d (left behind as in PHP): the file was removed", md.ID)
		}
		if _, ok, _ := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), md.ID); !ok {
			t.Errorf("media %d (left behind as in PHP): the row was deleted", md.ID)
		}
	}
	if _, ok, _ := store.MemoryByIDWithTrashed(context.Background(), a.Store.Read(), m.ID); ok {
		t.Error("the memory row is still there")
	}
	if c := tableCounts(t, a.Store.Read()); c["memory_tag"]+c["child_memory"]+c["memories_fts"] != 0 {
		t.Errorf("rows left: %v", c)
	}
	if _, err := memories.ForceDelete(context.Background(), deps(a), m.ID); !errors.Is(err, store.ErrNoMemory) {
		t.Errorf("again: %v", err)
	}
}

// TestTagsOption_UsesTheSlugOfFindOrCreate: testkit.Tags keys each name by
// the slug Tag::findOrCreateByName would use, so a later find reuses it.
func TestTagsOption_UsesTheSlugOfFindOrCreate(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.Tags(" Ünïcode Tag ", "Ünïcode tag"))
	tag, ok, err := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "unicode-tag")
	if err != nil || !ok || tag.Name != "Ünïcode Tag" {
		t.Fatalf("tag %+v (found %v, %v)", tag, ok, err)
	}
	if got := memoryTagIDs(t, a, m.ID); !slices.Equal(got, []int64{tag.ID}) {
		t.Errorf("tags %v", got)
	}
	if again := findOrCreateTag(t, a, "unicode tag"); again.ID != tag.ID {
		t.Errorf("findOrCreate made tag %d", again.ID)
	}
}
