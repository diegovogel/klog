package testkit

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/diegovogel/klog/internal/store"
)

// Memory fixtures (architecture 13.3). They write through the store's
// mutators, so the search index stays right and the CheckSearchIndex that
// New registers holds; the few columns no mutator writes (a clipping's
// title and content, a media row's deleted_at) are set here, and none of
// them is indexed.

// MemoryOption changes the memory CreateMemory writes.
type MemoryOption func(*memorySpec)

type memorySpec struct {
	title    store.Text
	content  store.Text
	date     string
	author   int64
	trashed  bool
	tagPairs []string
	children []string
}

// Title sets the memory's title (default "Test Memory"); "" stores NULL, as
// ConvertEmptyStringsToNull leaves it.
func Title(s string) MemoryOption {
	return func(m *memorySpec) {
		m.title = store.Text{}
		if s != "" {
			m.title = store.NewText(s)
		}
	}
}

// Content stores raw as the memory's content exactly, without the
// sanitizer, as a hand-edited or imported row (D26). The default is NULL.
func Content(raw string) MemoryOption { return func(m *memorySpec) { m.content = store.NewText(raw) } }

// MemoryDate stores the memory_date text exactly (default
// "2026-01-14 00:00:00").
func MemoryDate(stored string) MemoryOption { return func(m *memorySpec) { m.date = stored } }

// Author sets the memory's user (default: a new member).
func Author(userID int64) MemoryOption { return func(m *memorySpec) { m.author = userID } }

// Trashed soft-deletes the memory once it is built (Memory::delete).
func Trashed() MemoryOption { return func(m *memorySpec) { m.trashed = true } }

// TagPairs attaches tags given as name, slug, name, slug...: in this order,
// reusing a tag that already has the slug (trashed or not), else creating
// it. Slugs are spelled out because the memories package computes them.
func TagPairs(pairs ...string) MemoryOption {
	return func(m *memorySpec) { m.tagPairs = append(m.tagPairs, pairs...) }
}

// Children attaches children by name, in this order, reusing a child of
// that exact name (trashed or not), else creating it.
func Children(names ...string) MemoryOption {
	return func(m *memorySpec) { m.children = append(m.children, names...) }
}

// nextFixture numbers the fixture authors and media of an app.
func (a *App) nextFixture() int64 { return a.fixtures.Add(1) }

// CreateMemory writes a memory through store.CreateMemory, attaches its
// tags and children, trashes it when asked, and returns the row as stored.
func (a *App) CreateMemory(t testing.TB, opts ...MemoryOption) store.Memory {
	t.Helper()
	spec := memorySpec{title: store.NewText("Test Memory"), date: "2026-01-14 00:00:00"}
	for _, opt := range opts {
		opt(&spec)
	}
	if len(spec.tagPairs)%2 != 0 {
		t.Fatalf("testkit: TagPairs needs name, slug pairs, got %q", spec.tagPairs)
	}
	if spec.author == 0 {
		spec.author = a.CreateUser(t, fmt.Sprintf("author%d@example.test", a.nextFixture()), store.RoleMember).ID
	}
	now := a.clock.Now()
	var id int64
	a.write(t, "CreateMemory", func(ctx context.Context, tx *store.Tx) (err error) {
		id, err = store.CreateMemory(ctx, tx, store.NewMemory{
			UserID: spec.author, Title: spec.title, Content: spec.content, MemoryDate: store.NewText(spec.date),
		}, now)
		if err != nil {
			return err
		}
		var tagIDs []int64
		for i := 0; i < len(spec.tagPairs); i += 2 {
			tag, ok, err := store.TagBySlugWithTrashed(ctx, tx, spec.tagPairs[i+1])
			if err != nil {
				return err
			}
			if !ok {
				if tag, err = store.CreateTag(ctx, tx, spec.tagPairs[i], spec.tagPairs[i+1], now); err != nil {
					return err
				}
			}
			if !slices.Contains(tagIDs, tag.ID) {
				tagIDs = append(tagIDs, tag.ID)
			}
		}
		if len(tagIDs) > 0 {
			if err := store.AttachTags(ctx, tx, id, tagIDs, now); err != nil {
				return err
			}
		}
		var childIDs []int64
		for _, name := range spec.children {
			child, ok, err := store.ChildByNameWithTrashed(ctx, tx, name)
			if err != nil {
				return err
			}
			if !ok {
				if child, err = store.CreateChild(ctx, tx, name, now); err != nil {
					return err
				}
			}
			if !slices.Contains(childIDs, child.ID) {
				childIDs = append(childIDs, child.ID)
			}
		}
		if len(childIDs) > 0 {
			if err := store.AttachChildren(ctx, tx, id, childIDs, now); err != nil {
				return err
			}
		}
		if spec.trashed {
			return store.SoftDeleteMemory(ctx, tx, id, now)
		}
		return nil
	})
	return a.Memory(t, id)
}

// Memory reads the memories row id as stored now, trashed or not.
func (a *App) Memory(t testing.TB, id int64) store.Memory {
	t.Helper()
	m, ok, err := store.MemoryByIDWithTrashed(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("testkit: memory %d: %v (found %v)", id, err, ok)
	}
	return m
}

// CreateTag writes a tag with the slug given, trashed when asked, and
// returns the row as stored.
func (a *App) CreateTag(t testing.TB, name, slug string, trashed bool) store.Tag {
	t.Helper()
	now := a.clock.Now()
	a.write(t, "CreateTag", func(ctx context.Context, tx *store.Tx) error {
		tag, err := store.CreateTag(ctx, tx, name, slug, now)
		if err != nil || !trashed {
			return err
		}
		return store.SoftDeleteTag(ctx, tx, tag.ID, now)
	})
	tag, ok, err := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), slug)
	if err != nil || !ok {
		t.Fatalf("testkit: tag %q: %v (found %v)", slug, err, ok)
	}
	return tag
}

// CreateChild writes a child, trashed when asked, and returns the row as
// stored.
func (a *App) CreateChild(t testing.TB, name string, trashed bool) store.Child {
	t.Helper()
	now := a.clock.Now()
	a.write(t, "CreateChild", func(ctx context.Context, tx *store.Tx) error {
		child, err := store.CreateChild(ctx, tx, name, now)
		if err != nil || !trashed {
			return err
		}
		return store.SoftDeleteChild(ctx, tx, child.ID, now)
	})
	child, ok, err := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), name)
	if err != nil || !ok {
		t.Fatalf("testkit: child %q: %v (found %v)", name, err, ok)
	}
	return child
}

// MediaOption changes the media row CreateMedia writes.
type MediaOption func(*mediaSpec)

type mediaSpec struct {
	mime, original, ext string
	typ                 store.MediaType
	status              store.ProcessingStatus
	order               int64
	trashed             bool
	// Set by the options in media.go.
	filename, path string
	file           []byte
	hasFile        bool
}

// MediaImage is MediaFactory::image (image/jpeg); it is also the default.
func MediaImage() MediaOption {
	return mediaKind("image/jpeg", "sample-image-landscape.jpg", "jpg", store.MediaImage, "")
}

// MediaVideo is MediaFactory::video (video/quicktime).
func MediaVideo() MediaOption {
	return mediaKind("video/quicktime", "sample-video-landscape.MOV", "mov", store.MediaVideo, "")
}

// MediaAudio is MediaFactory::audio (audio/mp4).
func MediaAudio() MediaOption {
	return mediaKind("audio/mp4", "sample-audio.m4a", "m4a", store.MediaAudio, "")
}

// MediaHEIC is MediaFactory::heic: image/heic, pending.
func MediaHEIC() MediaOption {
	return mediaKind("image/heic", "photo.heic", "heic", store.MediaImage, store.ProcessingPending)
}

// MediaMOV is MediaFactory::mov: video/quicktime, pending.
func MediaMOV() MediaOption {
	return mediaKind("video/quicktime", "video.MOV", "mov", store.MediaVideo, store.ProcessingPending)
}

func mediaKind(mime, original, ext string, typ store.MediaType, status store.ProcessingStatus) MediaOption {
	return func(m *mediaSpec) {
		m.mime, m.original, m.ext, m.typ = mime, original, ext, typ
		if status != "" {
			m.status = status
		}
	}
}

// MediaProcessing sets processing_status to processing.
func MediaProcessing() MediaOption {
	return func(m *mediaSpec) { m.status = store.ProcessingProcessing }
}

// MediaFailed sets processing_status to failed.
func MediaFailed() MediaOption { return func(m *mediaSpec) { m.status = store.ProcessingFailed } }

// MediaOrder sets the "order" column (default 0).
func MediaOrder(n int64) MediaOption { return func(m *mediaSpec) { m.order = n } }

// MediaTrashed soft-deletes the row once it is written.
func MediaTrashed() MediaOption { return func(m *mediaSpec) { m.trashed = true } }

const trashMediaSQL = `UPDATE media SET deleted_at = ?1, updated_at = ?1 WHERE id = ?2`

// CreateMedia writes a media row attached to the memory or clipping id
// (an image by default, complete, order 0) with a fixed fake uuid as its
// filename and uploads/2026/01/<uuid>.<ext> as its path, and returns the
// row as stored. No file is written unless MediaFile asks for one.
func (a *App) CreateMedia(t testing.TB, mediable store.MediableType, id int64, opts ...MediaOption) store.Media {
	t.Helper()
	spec := mediaSpec{status: store.ProcessingComplete}
	MediaImage()(&spec)
	for _, opt := range opts {
		opt(&spec)
	}
	uuid := fmt.Sprintf("00000000-0000-4000-8000-%012d", a.nextFixture())
	if spec.filename != "" {
		uuid = spec.filename
	}
	path := "uploads/2026/01/" + uuid + "." + spec.ext
	if spec.path != "" {
		path = spec.path
	}
	size := int64(1234567)
	if spec.hasFile {
		a.writeMediaFile(t, path, spec.file)
		size = int64(len(spec.file))
	}
	now := a.clock.Now()
	var mediaID int64
	a.write(t, "CreateMedia", func(ctx context.Context, tx *store.Tx) (err error) {
		mediaID, err = store.AddMedia(ctx, tx, store.NewMedia{
			MediableType: mediable, MediableID: id, Filename: uuid, OriginalFilename: spec.original,
			MimeType: spec.mime, Size: size, Path: path, Type: spec.typ,
			Order: spec.order, Status: spec.status,
		}, now)
		if err != nil || !spec.trashed {
			return err
		}
		_, err = tx.ExecContext(ctx, trashMediaSQL, store.FormatTime(now), mediaID)
		return err
	})
	m, ok, err := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), mediaID)
	if err != nil || !ok {
		t.Fatalf("testkit: media %d: %v (found %v)", mediaID, err, ok)
	}
	return m
}

// ClippingOption changes the web clipping CreateClipping writes.
type ClippingOption func(*clippingSpec)

type clippingSpec struct {
	title, content store.Text
	trashed        bool
}

// ClippingTitle sets the clipping's fetched title.
func ClippingTitle(s string) ClippingOption {
	return func(c *clippingSpec) { c.title = store.NewText(s) }
}

// ClippingContent stores raw as the clipping's content exactly (D26).
func ClippingContent(raw string) ClippingOption {
	return func(c *clippingSpec) { c.content = store.NewText(raw) }
}

// ClippingTrashed soft-deletes the clipping once it is written.
func ClippingTrashed() ClippingOption { return func(c *clippingSpec) { c.trashed = true } }

const setClippingTextSQL = `UPDATE web_clippings SET title = ?1, content = ?2 WHERE id = ?3`

// CreateClipping writes a web clipping of the memory through
// store.AddClipping (which reindexes the memory), sets its title and
// content when given, trashes it when asked, and returns the row as stored.
func (a *App) CreateClipping(t testing.TB, memoryID int64, url string, opts ...ClippingOption) store.WebClipping {
	t.Helper()
	var spec clippingSpec
	for _, opt := range opts {
		opt(&spec)
	}
	now := a.clock.Now()
	var id int64
	a.write(t, "CreateClipping", func(ctx context.Context, tx *store.Tx) (err error) {
		if id, err = store.AddClipping(ctx, tx, memoryID, url, now); err != nil {
			return err
		}
		if spec.title.Valid || spec.content.Valid {
			if _, err := tx.ExecContext(ctx, setClippingTextSQL, spec.title, spec.content, id); err != nil {
				return err
			}
		}
		if spec.trashed {
			return store.SoftDeleteClipping(ctx, tx, id, now)
		}
		return nil
	})
	c, ok, err := store.WebClippingByIDWithTrashed(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("testkit: web clipping %d: %v (found %v)", id, err, ok)
	}
	return c
}

// failInsertsTables are the tables FailInserts accepts: the domain tables,
// whose names are constants, so no SQL is built from a test's string.
var failInsertsTables = store.Tables

// FailInserts makes every insert into table fail until the test ends
// (a BEFORE INSERT trigger that raises ABORT), for tests of a rollback.
func (a *App) FailInserts(t testing.TB, table string) {
	t.Helper()
	if !slices.Contains(failInsertsTables, table) {
		t.Fatalf("testkit: FailInserts: %q is not a domain table", table)
	}
	trigger := "testkit_fail_inserts_" + table
	create := "CREATE TRIGGER " + trigger + " BEFORE INSERT ON " + table +
		" BEGIN SELECT RAISE(ABORT, 'testkit: inserts into " + table + " fail'); END"
	a.write(t, "FailInserts", func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, create)
		return err
	})
	t.Cleanup(func() {
		err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), "DROP TRIGGER IF EXISTS "+trigger)
			return err
		})
		if err != nil {
			t.Errorf("testkit: dropping the FailInserts trigger on %s: %v", table, err)
		}
	})
}

// write runs fn in one Write and fails the test on an error.
func (a *App) write(t testing.TB, what string, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return fn(tx.Context(), tx) }); err != nil {
		t.Fatalf("testkit: %s: %v", what, err)
	}
}

// staleIndexAllowed holds the tests that called AllowStaleIndex, and
// testsWithApp the tests New built an app on. The first New on a test
// registers the cleanup that forgets it in both, before every app's check,
// so it runs after all of them.
var staleIndexAllowed, testsWithApp sync.Map // testing.TB -> struct{}

// AllowStaleIndex turns off, for the test t, the search-index check New
// registers, for every app built on t: for a test that puts memories_fts
// out of step on purpose. Call it with the t given to New.
func AllowStaleIndex(t testing.TB) {
	staleIndexAllowed.Store(t, struct{}{})
	if _, ok := testsWithApp.Load(t); !ok {
		// No app yet: this cleanup runs after the checks of any app New
		// builds on t later.
		t.Cleanup(func() { staleIndexAllowed.Delete(t) })
	}
}

// forgetAtEnd is called by New before it registers its other cleanups.
func forgetAtEnd(t testing.TB) {
	if _, loaded := testsWithApp.LoadOrStore(t, struct{}{}); !loaded {
		t.Cleanup(func() {
			staleIndexAllowed.Delete(t)
			testsWithApp.Delete(t)
		})
	}
}

// checkSearchIndex is the cleanup New registers (architecture 4.5): the
// search index must match the memories when the test ends. It reads in one
// Write, so every statement sees the same snapshot even if a background
// writer is still running.
func (a *App) checkSearchIndex(t testing.TB) {
	t.Helper()
	if _, allowed := staleIndexAllowed.Load(t); allowed {
		return
	}
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return store.CheckSearchIndex(tx.Context(), tx) })
	if err != nil {
		t.Errorf("testkit: the search index does not match the memories when the test ends "+
			"(write memories through the store, or call testkit.AllowStaleIndex): %v", err)
	}
}
