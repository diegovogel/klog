package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Helpers of the memory store tests, shared by search_test.go and
// memories_read_test.go.

func appWrite(t *testing.T, a *testkit.App, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return fn(tx.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
}

func searchRowOf(t *testing.T, q store.Querier, id int64) (store.SearchRow, bool) {
	t.Helper()
	r, ok, err := store.SearchRowByID(context.Background(), q, id)
	if err != nil {
		t.Fatal(err)
	}
	return r, ok
}

func wantSearchRow(t *testing.T, q store.Querier, id int64, title, content, tags, urls string) {
	t.Helper()
	r, ok := searchRowOf(t, q, id)
	want := store.SearchRow{MemoryID: id, Title: store.NewText(title), Content: store.NewText(content),
		TagNames: store.NewText(tags), ClippingURLs: store.NewText(urls)}
	if !ok || r != want {
		t.Errorf("search row of memory %d: %+v (found %v), want %+v", id, r, ok, want)
	}
}

// count runs a count(*) query in the test (tests may hold SQL).
func count(t *testing.T, q store.Querier, query string, args ...any) int {
	t.Helper()
	var n int
	if err := q.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCreateMemory_IndexesInTheSameWrite(t *testing.T) {
	a := testkit.New(t)
	author := a.CreateUser(t, "a@example.test", store.RoleMember)
	now := a.Clock().Now()
	m := store.NewMemory{UserID: author.ID, Title: store.NewText("Café"), Content: store.NewText("<p>hello<br>world &amp; more</p>"),
		MemoryDate: store.NewText("2026-01-10 00:00:00")}

	// Inside the Write the row is there; a rollback takes both away.
	rollback := errors.New("roll back")
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		id, err := store.CreateMemory(tx.Context(), tx, m, now)
		if err != nil {
			return err
		}
		wantSearchRow(t, tx, id, "Café", "hello world & more", "", "")
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM memories`) + count(t, a.Store.Read(), `SELECT count(*) FROM memories_fts`); n != 0 {
		t.Fatalf("%d rows left after the rollback", n)
	}

	var id int64
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		if id, err = store.CreateMemory(ctx, tx, store.NewMemory{UserID: author.ID, MemoryDate: store.NewText("2026-01-10 00:00:00")}, now); err != nil {
			return err
		}
		zebra, err := store.CreateTag(ctx, tx, "zebra", "zebra", now)
		if err != nil {
			return err
		}
		apple, err := store.CreateTag(ctx, tx, "apple", "apple", now)
		if err != nil {
			return err
		}
		if _, err := store.AddClipping(ctx, tx, id, "https://example.com/b", now); err != nil {
			return err
		}
		if _, err := store.AddClipping(ctx, tx, id, "https://example.com/a", now); err != nil {
			return err
		}
		// Attached out of id order; the row lists tags by id (PHP's plan).
		return store.AttachTags(ctx, tx, id, []int64{apple.ID, zebra.ID}, now)
	})
	// A NULL title and content index as "".
	wantSearchRow(t, a.Store.Read(), id, "", "", "zebra apple", "https://example.com/b https://example.com/a")
	got := a.Memory(t, id)
	stamp := store.FormatTime(now)
	if got.Title.Valid || got.Content.Valid || got.CreatedAt.V != stamp || got.UpdatedAt.V != stamp || got.DeletedAt.Valid {
		t.Errorf("stored %+v", got)
	}
}

func TestSoftDeleteMemory_MassDeletesClippingMedia(t *testing.T) {
	a := testkit.New(t)
	first := a.CreateMemory(t)  // id 1, no clippings
	second := a.CreateMemory(t) // owns clipping 1, whose media must not go with memory 1
	other := a.CreateClipping(t, second.ID, "https://example.com/other")
	otherShot := a.CreateMedia(t, store.MediableWebClipping, other.ID)
	if first.ID != other.ID {
		t.Fatalf("memory %d and clipping %d: the type check needs equal ids", first.ID, other.ID)
	}

	m := a.CreateMemory(t, testkit.TagPairs("sun", "sun"))
	media := []store.Media{a.CreateMedia(t, store.MediableMemory, m.ID), a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaVideo())}
	a.Clock().Advance(time.Hour)
	oldTrash := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaTrashed())
	live := a.CreateClipping(t, m.ID, "https://example.com/live")
	liveMedia := []store.Media{a.CreateMedia(t, store.MediableWebClipping, live.ID, testkit.MediaOrder(1)),
		a.CreateMedia(t, store.MediableWebClipping, live.ID)}
	trashed := a.CreateClipping(t, m.ID, "https://example.com/trashed", testkit.ClippingTrashed())
	trashedMedia := a.CreateMedia(t, store.MediableWebClipping, trashed.ID)

	a.Clock().Advance(time.Hour)
	now := a.Clock().Now()
	stamp := store.FormatTime(now)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error { return store.SoftDeleteMemory(ctx, tx, m.ID, now) })

	read := func(id int64) store.Media {
		got, ok, err := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), id)
		if err != nil || !ok {
			t.Fatal(err, ok)
		}
		return got
	}
	for _, x := range append(media, liveMedia...) {
		if got := read(x.ID); got.DeletedAt.V != stamp || got.UpdatedAt.V != stamp {
			t.Errorf("media %d: deleted_at %v, updated_at %v; want both %s", x.ID, got.DeletedAt, got.UpdatedAt, stamp)
		}
	}
	if got := read(oldTrash.ID); got.DeletedAt != oldTrash.DeletedAt || got.UpdatedAt != oldTrash.UpdatedAt {
		t.Errorf("media trashed before: %+v, was %+v", got, oldTrash)
	}
	// Only live clippings are walked: a trashed clipping's media stay.
	for _, x := range []store.Media{trashedMedia, otherShot} {
		if got := read(x.ID); got.DeletedAt.Valid {
			t.Errorf("media %d was trashed", x.ID)
		}
	}
	clip := func(id int64) store.WebClipping {
		c, _, err := store.WebClippingByIDWithTrashed(context.Background(), a.Store.Read(), id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := clip(live.ID); c.DeletedAt.V != stamp || c.UpdatedAt.V != stamp {
		t.Errorf("live clipping: %+v", c)
	}
	if c := clip(trashed.ID); c.DeletedAt != trashed.DeletedAt {
		t.Errorf("trashed clipping restamped: %+v", c)
	}
	if got := a.Memory(t, m.ID); got.DeletedAt.V != stamp || got.UpdatedAt.V != stamp {
		t.Errorf("memory: %+v", got)
	}
	if _, ok := searchRowOf(t, a.Store.Read(), m.ID); ok {
		t.Error("the trashed memory kept its search row")
	}
	wantSearchRow(t, a.Store.Read(), second.ID, "Test Memory", "", "", "https://example.com/other")
	// The pivots stay, as a soft delete leaves them.
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM memory_tag WHERE memory_id = ?`, m.ID); n != 1 {
		t.Errorf("%d memory_tag rows", n)
	}

	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.SoftDeleteMemory(tx.Context(), tx, 999, now)
	})
	if !errors.Is(err, store.ErrNoMemory) {
		t.Errorf("a missing memory: %v", err)
	}
}

func TestForceDeleteMemory_ReturnsPathsAndCascadesPivots(t *testing.T) {
	a := testkit.New(t)
	keep := a.CreateMemory(t, testkit.TagPairs("sun", "sun"), testkit.Children("Amy"))
	m := a.CreateMemory(t, testkit.TagPairs("sun", "sun", "rain", "rain"), testkit.Children("Amy", "Zed"))
	m1 := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaOrder(2))
	m2 := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaAudio())
	trashedMedia := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaTrashed())
	c := a.CreateClipping(t, m.ID, "https://example.com/a")
	shot := a.CreateMedia(t, store.MediableWebClipping, c.ID, testkit.MediaOrder(5))
	second := a.CreateMedia(t, store.MediableWebClipping, c.ID, testkit.MediaOrder(0))
	trashedClip := a.CreateClipping(t, m.ID, "https://example.com/t", testkit.ClippingTrashed())

	var paths []string
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		paths, err = store.ForceDeleteMemory(ctx, tx, m.ID)
		return err
	})
	if want := []string{m1.Path, m2.Path, shot.Path}; !slices.Equal(paths, want) {
		t.Errorf("paths %q, want %q", paths, want)
	}
	q := a.Store.Read()
	for _, c := range []struct {
		query string
		arg   int64
		want  int
	}{
		{`SELECT count(*) FROM memories WHERE id = ?`, m.ID, 0},
		{`SELECT count(*) FROM memory_tag WHERE memory_id = ?`, m.ID, 0},
		{`SELECT count(*) FROM child_memory WHERE memory_id = ?`, m.ID, 0},
		{`SELECT count(*) FROM memories_fts WHERE rowid = ?`, m.ID, 0},
		{`SELECT count(*) FROM web_clippings WHERE id = ?`, c.ID, 0},
		{`SELECT count(*) FROM media WHERE id IN (?, ?, ?)`, 0, 0},
		// PHP leaves these: trashed media and clippings, and every media
		// row of a clipping after its screenshot.
		{`SELECT count(*) FROM media WHERE id = ?`, trashedMedia.ID, 1},
		{`SELECT count(*) FROM media WHERE id = ?`, second.ID, 1},
		{`SELECT count(*) FROM web_clippings WHERE id = ?`, trashedClip.ID, 1},
		{`SELECT count(*) FROM tags`, 0, 2},
		{`SELECT count(*) FROM children`, 0, 2},
		{`SELECT count(*) FROM memory_tag WHERE memory_id = ?`, keep.ID, 1},
	} {
		args := []any{c.arg}
		if c.query == `SELECT count(*) FROM media WHERE id IN (?, ?, ?)` {
			args = []any{m1.ID, m2.ID, shot.ID}
		} else if c.arg == 0 {
			args = nil
		}
		if n := count(t, q, c.query, args...); n != c.want {
			t.Errorf("%s %v: %d, want %d", c.query, args, n, c.want)
		}
	}
	wantSearchRow(t, q, keep.ID, "Test Memory", "", "sun", "")

	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.ForceDeleteMemory(tx.Context(), tx, m.ID)
		return err
	})
	if !errors.Is(err, store.ErrNoMemory) {
		t.Errorf("a missing memory: %v", err)
	}
}

func TestRestoreTag_ReindexesLiveMemoriesOnly(t *testing.T) {
	a := testkit.New(t)
	live := a.CreateMemory(t, testkit.TagPairs("sun", "sun", "rain", "rain"))
	trashed := a.CreateMemory(t, testkit.TagPairs("sun", "sun"), testkit.Trashed())
	untagged := a.CreateMemory(t)
	tag, _, err := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "sun")
	if err != nil {
		t.Fatal(err)
	}

	a.Clock().Advance(time.Hour)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteTag(ctx, tx, tag.ID, a.Clock().Now())
	})
	wantSearchRow(t, a.Store.Read(), live.ID, "Test Memory", "", "rain", "")

	a.Clock().Advance(time.Hour)
	stamp := store.FormatTime(a.Clock().Now())
	var statements []string
	ctx := store.ObserveStatements(context.Background(), func(q string) { statements = append(statements, q) })
	if err := a.Store.Write(ctx, func(tx *store.Tx) error { return store.RestoreTag(tx.Context(), tx, tag.ID, a.Clock().Now()) }); err != nil {
		t.Fatal(err)
	}
	// sun (id 1) comes before rain (id 2): the row lists tags by id.
	wantSearchRow(t, a.Store.Read(), live.ID, "Test Memory", "", "sun rain", "")
	wantSearchRow(t, a.Store.Read(), untagged.ID, "Test Memory", "", "", "")
	if _, ok := searchRowOf(t, a.Store.Read(), trashed.ID); ok {
		t.Error("the trashed memory was indexed")
	}
	inserts := 0
	for _, s := range statements {
		if s == "INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (?, ?, ?, ?, ?)" {
			inserts++
		}
	}
	if inserts != 1 {
		t.Errorf("%d search rows written, want 1 (the live memory)", inserts)
	}
	got, _, _ := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "sun")
	if got.DeletedAt.Valid || got.UpdatedAt.V != stamp {
		t.Errorf("restored tag %+v", got)
	}

	// Restoring a live tag saves nothing.
	a.Clock().Advance(time.Hour)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.RestoreTag(ctx, tx, tag.ID, a.Clock().Now())
	})
	if again, _, _ := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "sun"); again != got {
		t.Errorf("restoring a live tag changed it: %+v", again)
	}
}

// pivotTagIDs lists a memory's memory_tag rows in row order, so the order
// of the attaches shows (MemoryTagIDs orders by tag id).
func pivotTagIDs(t *testing.T, a *testkit.App, memoryID int64) []int64 {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), `SELECT tag_id FROM memory_tag WHERE memory_id = ? ORDER BY id`, memoryID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestSyncTags_DetachesAttachesAndReindexes(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.TagPairs("a", "a", "b", "b"))
	c := a.CreateTag(t, "c", "c", false)
	d := a.CreateTag(t, "d", "d", false)
	pivot := func() []int64 { return pivotTagIDs(t, a, m.ID) }
	before := count(t, a.Store.Read(), `SELECT id FROM memory_tag WHERE memory_id = ? AND tag_id = 2`, m.ID)

	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SyncTags(ctx, tx, m.ID, []int64{c.ID, 2, c.ID}, a.Clock().Now())
	})
	if got := pivot(); !slices.Equal(got, []int64{2, c.ID}) {
		t.Errorf("after sync: tags %v", got)
	}
	// The row that stays is untouched.
	if after := count(t, a.Store.Read(), `SELECT id FROM memory_tag WHERE memory_id = ? AND tag_id = 2`, m.ID); after != before {
		t.Errorf("the kept pivot row changed from %d to %d", before, after)
	}
	wantSearchRow(t, a.Store.Read(), m.ID, "Test Memory", "", "b c", "")

	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.AttachTagsWithoutDetaching(ctx, tx, m.ID, []int64{d.ID, 1, c.ID, 1}, a.Clock().Now())
	})
	if got := pivot(); !slices.Equal(got, []int64{2, c.ID, d.ID, 1}) {
		t.Errorf("after attach without detaching: tags %v", got)
	}
	// The row lists tags by id, whatever the pivot order.
	wantSearchRow(t, a.Store.Read(), m.ID, "Test Memory", "", "a b c d", "")

	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SyncTags(ctx, tx, m.ID, nil, a.Clock().Now())
	})
	if got := pivot(); len(got) != 0 {
		t.Errorf("after an empty sync: tags %v", got)
	}
	wantSearchRow(t, a.Store.Read(), m.ID, "Test Memory", "", "", "")
}

func TestSyncTags_AttachesInFirstOccurrenceOrder(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	x, y := a.CreateTag(t, "x", "x", false), a.CreateTag(t, "y", "y", false)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SyncTags(ctx, tx, m.ID, []int64{y.ID, x.ID, y.ID}, a.Clock().Now())
	})
	if got := pivotTagIDs(t, a, m.ID); !slices.Equal(got, []int64{y.ID, x.ID}) {
		t.Errorf("pivot rows %v, want %v", got, []int64{y.ID, x.ID})
	}
}

func TestRestoreMemory_ReindexesAndKeepsLiveUntouched(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t, testkit.TagPairs("sun", "sun"))
	a.CreateClipping(t, m.ID, "https://example.com/a")
	a.Clock().Advance(time.Hour)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	if _, ok := searchRowOf(t, a.Store.Read(), m.ID); ok {
		t.Fatal("the trashed memory kept its search row")
	}

	a.Clock().Advance(time.Hour)
	stamp := store.FormatTime(a.Clock().Now())
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.RestoreMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	got := a.Memory(t, m.ID)
	if got.DeletedAt.Valid || got.UpdatedAt.V != stamp {
		t.Errorf("restored memory %+v, want deleted_at NULL and updated_at %s", got, stamp)
	}
	// The memory only: its clipping stays trashed, so its URL is not indexed.
	wantSearchRow(t, a.Store.Read(), m.ID, "Test Memory", "", "sun", "")

	// Restoring a live memory saves nothing.
	a.Clock().Advance(time.Hour)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.RestoreMemory(ctx, tx, m.ID, a.Clock().Now())
	})
	if again := a.Memory(t, m.ID); again != got {
		t.Errorf("restoring a live memory changed it: %+v, was %+v", again, got)
	}

	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.RestoreMemory(tx.Context(), tx, 999, a.Clock().Now())
	})
	if !errors.Is(err, store.ErrNoMemory) {
		t.Errorf("a missing memory: %v", err)
	}
}

func TestAddClipping_MissingMemory(t *testing.T) {
	a := testkit.New(t)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.AddClipping(tx.Context(), tx, 999, "https://example.com/", a.Clock().Now())
		return err
	})
	if !errors.Is(err, store.ErrNoMemory) {
		t.Errorf("a missing memory: %v", err)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM web_clippings`); n != 0 {
		t.Errorf("%d web clippings written", n)
	}
}

func TestRestoreChild_AndChildMemoryIDs(t *testing.T) {
	a := testkit.New(t)
	live := a.CreateMemory(t, testkit.Children("Amy"))
	a.CreateMemory(t, testkit.Children("Amy"), testkit.Trashed())
	later := a.CreateMemory(t, testkit.Children("Amy", "Zed"))
	a.CreateMemory(t, testkit.Children("Zed"))
	amy, _, err := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Amy")
	if err != nil {
		t.Fatal(err)
	}
	// Live memories only, in id order.
	ids, err := store.ChildMemoryIDs(context.Background(), a.Store.Read(), amy.ID)
	if err != nil || !slices.Equal(ids, []int64{live.ID, later.ID}) {
		t.Errorf("ChildMemoryIDs = %v, %v; want %v", ids, err, []int64{live.ID, later.ID})
	}

	a.Clock().Advance(time.Hour)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.SoftDeleteChild(ctx, tx, amy.ID, a.Clock().Now())
	})
	a.Clock().Advance(time.Hour)
	stamp := store.FormatTime(a.Clock().Now())
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.RestoreChild(ctx, tx, amy.ID, a.Clock().Now())
	})
	got, _, err := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Amy")
	if err != nil || got.DeletedAt.Valid || got.UpdatedAt.V != stamp {
		t.Errorf("restored child %+v (%v), want deleted_at NULL and updated_at %s", got, err, stamp)
	}

	// Restoring a live child saves nothing.
	a.Clock().Advance(time.Hour)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.RestoreChild(ctx, tx, amy.ID, a.Clock().Now())
	})
	if again, _, _ := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Amy"); again != got {
		t.Errorf("restoring a live child changed it: %+v", again)
	}
}

func TestCompletedUploadForUser_OwnCompletedSessionOnly(t *testing.T) {
	a := testkit.New(t)
	owner := a.CreateUser(t, "owner@example.test", store.RoleMember)
	other := a.CreateUser(t, "other@example.test", store.RoleMember)
	stamp := store.NewText(store.FormatTime(a.Clock().Now()))
	session := func(id string, userID int64, completed bool) store.UploadSession {
		u := store.UploadSession{ID: id, UserID: userID, OriginalFilename: "a.jpg", MimeType: "image/jpeg", TotalSize: 10,
			TotalChunks: 1, ReceivedChunks: 1, ReceivedChunkIndices: "[0]", CreatedAt: stamp, UpdatedAt: stamp}
		if completed {
			u.Path, u.CompletedAt = store.NewText("uploads/2026/01/"+id+".jpg"), stamp
		}
		return u
	}
	done := session("019b2f3e-8f00-7abc-8def-0123456789ab", owner.ID, true)
	othersDone := session("019b2f3e-8f00-7abc-8def-0123456789ac", other.ID, true)
	pending := session("019b2f3e-8f00-7abc-8def-0123456789ad", owner.ID, false)
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		for _, u := range []store.UploadSession{done, othersDone, pending} {
			if err := store.ImportUploadSession(ctx, tx, u); err != nil {
				return err
			}
		}
		return nil
	})
	for _, c := range []struct {
		name   string
		id     string
		userID int64
		want   bool
	}{
		{"own completed session", done.ID, owner.ID, true},
		{"another user's session", othersDone.ID, owner.ID, false},
		{"the owner reading it is a hit", othersDone.ID, other.ID, true},
		{"an incomplete session", pending.ID, owner.ID, false},
		{"the id upper-cased", "019b2f3e-8f00-7abc-8def-0123456789AB", owner.ID, false},
		{"no such session", "019b2f3e-8f00-7abc-8def-0123456789ff", owner.ID, false},
	} {
		got, ok, err := store.CompletedUploadForUser(context.Background(), a.Store.Read(), c.id, c.userID)
		if err != nil || ok != c.want {
			t.Errorf("%s: found %v (%v), want %v", c.name, ok, err, c.want)
			continue
		}
		if c.want && got.ID != c.id {
			t.Errorf("%s: got session %+v", c.name, got)
		}
	}
	got, _, _ := store.CompletedUploadForUser(context.Background(), a.Store.Read(), done.ID, owner.ID)
	if got != done {
		t.Errorf("read %+v, want %+v", got, done)
	}
}
