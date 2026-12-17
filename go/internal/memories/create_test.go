package memories_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// create runs memories.Create with the app's deps.
func create(a *testkit.App, ctx context.Context, in memories.CreateInput) (int64, error) {
	return memories.Create(ctx, deps(a), in)
}

// mediaRows reads every media row, by id.
func mediaRows(t *testing.T, a *testkit.App) []store.Media {
	t.Helper()
	var out []store.Media
	for _, id := range ids(t, a.Store.Read(), `SELECT id FROM media ORDER BY id`) {
		m, _, err := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), id)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

var placedPath = regexp.MustCompile(`^uploads/2026/01/([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})\.([a-z0-9]+)$`)

// TestCreate_StoresEveryPart: one Create writes the memory, its uploads
// and files (each list numbered from 0), clippings, children and tags in
// PHP's order, with the stored forms of every column, and the search row.
func TestCreate_StoresEveryPart(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	emma := a.CreateChild(t, "Emma", false)
	sun := a.CreateTag(t, "Sun", "sun", false)
	completedUpload(t, a, "0196a1b2-0000-7000-8000-000000000001", user.ID, "audio/mp4", "uploads/2026/01/aaaa.m4a")
	completedUpload(t, a, "0196a1b2-0000-7000-8000-000000000002", user.ID, "video/quicktime", "uploads/2025/12/bbbb.mov")
	png := spool(t, a, "1", []byte("png bytes"))
	heic := spool(t, a, "2", []byte("heic bytes"))
	webm := spool(t, a, "3", []byte("webm bytes"))
	raw := `<p onclick="x()">Hi <script>alert(1)</script><b>there</b></p>`
	id, err := create(a, context.Background(), memories.CreateInput{
		UserID: user.ID, Title: store.NewText("Day out"), Content: store.NewText(raw), MemoryDate: "2026-01-14",
		Uploads: []string{"0196a1b2-0000-7000-8000-000000000001", "0196a1b2-0000-7000-8000-000000000002"},
		Files: []memories.FileRef{
			{Spooled: png, ClientName: `C:\fakepath\photo.jpg`, ClientType: "image/jpeg", Detected: "image/png", Size: 9},
			{Spooled: heic, ClientName: "../../x.heic", ClientType: "image/heic", Detected: "image/heic", Size: 10},
			{Spooled: webm, ClientName: "voice", ClientType: "audio/webm", Detected: "video/webm", Size: 11},
		},
		Clippings: []string{"https://example.com/b", "https://example.com/a"},
		ChildIDs:  []int64{emma.ID}, NewChildren: []string{"  Liam ", "Emma"},
		TagIDs: []int64{sun.ID}, NewTags: []string{"Garden", "sun"},
	})
	if err != nil {
		t.Fatal(err)
	}

	m := a.Memory(t, id)
	content, _ := sanitize.Memory(raw)
	if m.UserID != user.ID || m.Title.V != "Day out" || m.Content.V != content.String() || m.MemoryDate.V != "2026-01-14 00:00:00" ||
		m.CreatedAt.V != "2026-01-15 12:00:00" {
		t.Errorf("memory %+v", m)
	}
	type row struct {
		orig, mime string
		typ        store.MediaType
		order      int64
		status     store.ProcessingStatus
		size       int64
	}
	want := []row{
		{"clip.bin", "audio/mp4", store.MediaAudio, 0, store.ProcessingComplete, 4096},
		{"clip.bin", "video/quicktime", store.MediaVideo, 1, store.ProcessingPending, 4096},
		{"photo.jpg", "image/png", store.MediaImage, 0, store.ProcessingComplete, 9},
		{"x.heic", "image/heic", store.MediaImage, 1, store.ProcessingPending, 10},
		{"voice", "audio/webm", store.MediaAudio, 2, store.ProcessingComplete, 11},
	}
	rows := mediaRows(t, a)
	if len(rows) != len(want) {
		t.Fatalf("%d media rows", len(rows))
	}
	exts := []string{"png", "heic", "webm"}
	for i, r := range rows {
		w := want[i]
		if r.MediableType != store.MediableMemory || r.MediableID != id || r.OriginalFilename != w.orig || r.MimeType != w.mime ||
			r.Type != w.typ || r.Order != w.order || r.ProcessingStatus != w.status || r.Size != w.size {
			t.Errorf("media %d: %+v, want %+v", r.ID, r, w)
		}
		if i < 2 {
			if wantPath := []string{"uploads/2026/01/aaaa.m4a", "uploads/2025/12/bbbb.mov"}[i]; r.Path != wantPath ||
				r.Filename != []string{"aaaa", "bbbb"}[i] {
				t.Errorf("upload media %d: filename %q path %q", r.ID, r.Filename, r.Path)
			}
			continue
		}
		p := placedPath.FindStringSubmatch(r.Path)
		if p == nil || p[1] != r.Filename || p[2] != exts[i-2] {
			t.Errorf("file media %d: filename %q path %q", r.ID, r.Filename, r.Path)
			continue
		}
		if !exists(t, a, "media/"+r.Path) {
			t.Errorf("media %d: no file at %s", r.ID, r.Path)
		}
	}
	for _, s := range []string{png, heic, webm} {
		if exists(t, a, s) {
			t.Errorf("spooled file %s is still there", s)
		}
	}

	if got := ids(t, a.Store.Read(), `SELECT id FROM web_clippings WHERE memory_id = ? ORDER BY id`, id); len(got) != 2 {
		t.Errorf("clippings %v", got)
	}
	liam, _, _ := store.ChildByNameWithTrashed(context.Background(), a.Store.Read(), "Liam")
	if got := ids(t, a.Store.Read(), `SELECT child_id FROM child_memory WHERE memory_id = ? ORDER BY id`, id); !slices.Equal(got, []int64{emma.ID, liam.ID}) {
		t.Errorf("children %v, want Emma %d then Liam %d", got, emma.ID, liam.ID)
	}
	garden, _, _ := store.TagBySlugWithTrashed(context.Background(), a.Store.Read(), "garden")
	if got := ids(t, a.Store.Read(), `SELECT tag_id FROM memory_tag WHERE memory_id = ? ORDER BY id`, id); !slices.Equal(got, []int64{sun.ID, garden.ID}) {
		t.Errorf("tags %v, want Sun %d then Garden %d", got, sun.ID, garden.ID)
	}
	r, ok, err := store.SearchRowByID(context.Background(), a.Store.Read(), id)
	if err != nil || !ok || r.Title.V != "Day out" || r.Content.V != sanitize.IndexText(content.String()) || r.TagNames.V != "Sun Garden" ||
		r.ClippingURLs.V != "https://example.com/b https://example.com/a" {
		t.Errorf("search row %+v (found %v, %v)", r, ok, err)
	}

	// Content that is empty after trim, and no title, are NULL.
	id2, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, Content: store.NewText(" \n "), MemoryDate: "2026-01-15"})
	if err != nil {
		t.Fatal(err)
	}
	if m := a.Memory(t, id2); m.Title.Valid || m.Content.Valid {
		t.Errorf("title %+v, content %+v, want NULL", m.Title, m.Content)
	}
}

// TestCreate_JobsCommitWithTheRows: a media row that needs optimizing is
// stored pending and its optimize_media job is in the same Write: present
// when the memory is stored, absent when it is not (D10, architecture 8.1).
func TestCreate_JobsCommitWithTheRows(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	completedUpload(t, a, "0196a1b2-0000-7000-8000-000000000001", user.ID, "video/webm", "uploads/2026/01/up.webm")
	in := func() memories.CreateInput {
		return memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Uploads: []string{"0196a1b2-0000-7000-8000-000000000001"},
			Files: []memories.FileRef{
				{Spooled: spool(t, a, "1", []byte("a")), ClientName: "a.heic", ClientType: "image/heic", Detected: "image/heic", Size: 1},
				{Spooled: spool(t, a, "2", []byte("b")), ClientName: "b.png", ClientType: "image/png", Detected: "image/png", Size: 1},
				{Spooled: spool(t, a, "3", []byte("c")), ClientName: "c.mov", ClientType: "video/quicktime", Detected: "video/quicktime", Size: 1},
			},
			Clippings: []string{"https://example.com/"}}
	}

	a.FailInserts(t, "web_clippings")
	if _, err := create(a, context.Background(), in()); err == nil {
		t.Fatal("the store did not fail")
	}
	if c := tableCounts(t, a.Store.Read()); c["jobs"] != 0 || c["media"] != 0 {
		t.Fatalf("after the rollback: %v", c)
	}
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER testkit_fail_inserts_web_clippings`)
		return err
	})

	// A failing job insert must take the memory with it: a job queued in a
	// later Write (PHP's afterCommit) would leave the rows behind here.
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TRIGGER test_fail_jobs BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'no jobs'); END`)
		return err
	})
	if _, err := create(a, context.Background(), in()); err == nil || !strings.Contains(err.Error(), "no jobs") {
		t.Fatalf("with the job insert failing: %v", err)
	}
	if c := tableCounts(t, a.Store.Read()); c["memories"]+c["media"]+c["memories_fts"]+c["web_clippings"]+c["jobs"] != 0 {
		t.Fatalf("after a failed job insert: %v", c)
	}
	if files := mediaFiles(t, a); len(files) != 0 {
		t.Fatalf("files left after a failed job insert: %v", files)
	}
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP TRIGGER test_fail_jobs`)
		return err
	})

	if _, err := create(a, context.Background(), in()); err != nil {
		t.Fatal(err)
	}
	var pending []string
	for _, m := range mediaRows(t, a) {
		if m.ProcessingStatus == store.ProcessingPending {
			pending = append(pending, fmt.Sprintf(`{"media_id":%d}`, m.ID))
		}
	}
	rows, err := a.Store.Read().QueryContext(context.Background(),
		`SELECT kind, payload, state, attempts, max_attempts, run_after, created_at FROM jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var payloads []string
	for rows.Next() {
		var kind, payload, state string
		var attempts, maxAttempts, runAfter, createdAt int64
		if err := rows.Scan(&kind, &payload, &state, &attempts, &maxAttempts, &runAfter, &createdAt); err != nil {
			t.Fatal(err)
		}
		now := a.Clock().Now().Unix()
		if kind != "optimize_media" || state != "queued" || attempts != 0 || maxAttempts != 2 || runAfter != now || createdAt != now {
			t.Errorf("job %s %s %s %d/%d at %d, %d", kind, payload, state, attempts, maxAttempts, runAfter, createdAt)
		}
		payloads = append(payloads, payload)
	}
	if len(pending) != 3 || !slices.Equal(payloads, pending) {
		t.Errorf("jobs %q, want one per pending media row %q", payloads, pending)
	}
}

// TestCreate_UnknownUploadRollsBackEverything: an upload id with no
// completed session fails the whole store with ErrUploadNotFound: no row of
// any table, no search row, no job, and the files placed before the Write
// are removed.
func TestCreate_UnknownUploadRollsBackEverything(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	completedUpload(t, a, "0196a1b2-0000-7000-8000-000000000001", user.ID, "image/heic", "uploads/2026/01/up.heic")
	before := tableCounts(t, a.Store.Read())
	_, err := create(a, context.Background(), memories.CreateInput{
		UserID: user.ID, Title: store.NewText("Lost"), MemoryDate: "2026-01-14",
		Uploads: []string{"0196a1b2-0000-7000-8000-000000000001", "0196a1b2-0000-7000-8000-00000000dead"},
		Files: []memories.FileRef{{Spooled: spool(t, a, "1", []byte("x")), ClientName: "a.heic", ClientType: "image/heic",
			Detected: "image/heic", Size: 1}},
		Clippings: []string{"https://example.com/"}, NewChildren: []string{"Liam"}, NewTags: []string{"lost"},
	})
	if !errors.Is(err, memories.ErrUploadNotFound) {
		t.Fatalf("err %v, want ErrUploadNotFound", err)
	}
	if after := tableCounts(t, a.Store.Read()); !mapsEqual(after, before) {
		t.Errorf("rows %v, before %v", after, before)
	}
	if files := mediaFiles(t, a); len(files) != 0 {
		t.Errorf("files left: %v", files)
	}
}

func mapsEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestCreate_RemovesPlacedFilesWhenTheWriteFails: when the Write fails
// after the files were placed (a clipping insert here), or a later file
// cannot be placed, every file placed so far is removed and no row stays.
func TestCreate_RemovesPlacedFilesWhenTheWriteFails(t *testing.T) {
	t.Run("the write fails", func(t *testing.T) {
		a := testkit.New(t)
		user := a.CreateUser(t, "me@example.test", store.RoleMember)
		a.FailInserts(t, "web_clippings")
		_, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14",
			Files: []memories.FileRef{
				{Spooled: spool(t, a, "1", []byte("a")), ClientName: "a.png", ClientType: "image/png", Detected: "image/png", Size: 1},
				{Spooled: spool(t, a, "2", []byte("b")), ClientName: "b.png", ClientType: "image/png", Detected: "image/png", Size: 1},
			},
			Clippings: []string{"https://example.com/"}})
		if err == nil || !strings.Contains(err.Error(), "inserts into web_clippings fail") {
			t.Fatalf("err %v", err)
		}
		if files := mediaFiles(t, a); len(files) != 0 {
			t.Errorf("files left: %v", files)
		}
		if c := tableCounts(t, a.Store.Read()); c["memories"]+c["media"]+c["memories_fts"] != 0 {
			t.Errorf("rows left: %v", c)
		}
	})
	t.Run("a later file cannot be placed", func(t *testing.T) {
		a := testkit.New(t)
		user := a.CreateUser(t, "me@example.test", store.RoleMember)
		_, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14",
			Files: []memories.FileRef{
				{Spooled: spool(t, a, "1", []byte("a")), ClientName: "a.png", ClientType: "image/png", Detected: "image/png", Size: 1},
				{Spooled: a.SpoolDir() + "/test/missing", ClientName: "b.png", ClientType: "image/png", Detected: "image/png", Size: 1},
			}})
		if err == nil {
			t.Fatal("no error")
		}
		if files := mediaFiles(t, a); len(files) != 0 {
			t.Errorf("files left: %v", files)
		}
		if c := tableCounts(t, a.Store.Read()); c["memories"] != 0 {
			t.Errorf("rows left: %v", c)
		}
	})
}

// TestCreate_PanicInWriteRemovesPlacedFiles: a panic inside the Write (the
// server's recover makes it a 500) rolls the rows back and still removes
// the placed files.
func TestCreate_PanicInWriteRemovesPlacedFiles(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	ctx := store.ObserveStatements(context.Background(), func(q string) {
		if strings.Contains(q, "INSERT INTO web_clippings") {
			panic("boom")
		}
	})
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = create(a, ctx, memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14",
			Files: []memories.FileRef{
				{Spooled: spool(t, a, "1", []byte("a")), ClientName: "a.png", ClientType: "image/png", Detected: "image/png", Size: 1},
			},
			Clippings: []string{"https://example.com/"}})
	}()
	if recovered != "boom" {
		t.Fatalf("recovered %v", recovered)
	}
	if files := mediaFiles(t, a); len(files) != 0 {
		t.Errorf("files left: %v", files)
	}
	if c := tableCounts(t, a.Store.Read()); c["memories"]+c["media"]+c["memories_fts"] != 0 {
		t.Errorf("rows left: %v", c)
	}
	// The write connection is free again.
	if _, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14"}); err != nil {
		t.Errorf("the next store: %v", err)
	}
}

// TestCreate_DuplicateIdsAttachOnce: a child or tag named twice, by id or
// by a name that finds it, is attached once (Collection::unique).
func TestCreate_DuplicateIdsAttachOnce(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	emma := a.CreateChild(t, "Emma", false)
	sun := a.CreateTag(t, "Sun", "sun", false)
	id, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14",
		ChildIDs: []int64{emma.ID, emma.ID}, NewChildren: []string{"Emma", " Emma "},
		TagIDs: []int64{sun.ID, sun.ID}, NewTags: []string{"sun", "SUN", " Sun"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(t, a.Store.Read(), `SELECT child_id FROM child_memory WHERE memory_id = ?`, id); !slices.Equal(got, []int64{emma.ID}) {
		t.Errorf("children %v", got)
	}
	if got := ids(t, a.Store.Read(), `SELECT tag_id FROM memory_tag WHERE memory_id = ?`, id); !slices.Equal(got, []int64{sun.ID}) {
		t.Errorf("tags %v", got)
	}
	if c := tableCounts(t, a.Store.Read()); c["children"] != 1 || c["tags"] != 1 {
		t.Errorf("rows %v", c)
	}
}

// TestCreate_SameUploadTwiceIs404 (D9): an attach deletes the session it
// takes, so the same id named twice in one request is ErrUploadNotFound
// with nothing stored (the session kept by the rollback), and a later
// request naming it again is ErrUploadNotFound too.
func TestCreate_SameUploadTwiceIs404(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	const up = "0196a1b2-0000-7000-8000-000000000001"
	completedUpload(t, a, up, user.ID, "image/heic", "uploads/2026/01/up.heic")
	before := tableCounts(t, a.Store.Read())
	_, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Uploads: []string{up, up}})
	if !errors.Is(err, memories.ErrUploadNotFound) {
		t.Fatalf("one request naming it twice: %v, want ErrUploadNotFound", err)
	}
	if after := tableCounts(t, a.Store.Read()); !maps.Equal(after, before) {
		t.Errorf("rows %v, before %v", after, before)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM upload_sessions WHERE id = ?`, up); n != 1 {
		t.Fatalf("%d upload sessions after the rollback, want 1", n)
	}

	if _, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Uploads: []string{up}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM upload_sessions`); n != 0 {
		t.Errorf("%d upload sessions after the attach, want 0", n)
	}
	_, err = create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-15", Uploads: []string{up}})
	if !errors.Is(err, memories.ErrUploadNotFound) {
		t.Fatalf("a second request: %v, want ErrUploadNotFound", err)
	}
	rows := mediaRows(t, a)
	if len(rows) != 1 || rows[0].Path != "uploads/2026/01/up.heic" || rows[0].Filename != "up" {
		t.Errorf("media %+v", rows)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM memories`); n != 1 {
		t.Errorf("%d memories, want 1", n)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM jobs`); n != 1 {
		t.Errorf("%d jobs, want the first attach's only", n)
	}
}

// TestCreate_UploadWithAliasMimeIsAnErrorAndRollsBack: a completed session
// holding an alias (an imported session from before PR 52) is
// MimeType::mediaTypeFromMime's exception, and nothing is stored.
func TestCreate_UploadWithAliasMimeIsAnErrorAndRollsBack(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	const up = "0196a1b2-0000-7000-8000-000000000001"
	completedUpload(t, a, up, user.ID, "audio/x-m4a", "uploads/2026/01/up.m4a")
	_, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Uploads: []string{up},
		NewTags: []string{"x"}})
	if err == nil || err.Error() != "Unexpected mime type: audio/x-m4a" {
		t.Fatalf("err %v", err)
	}
	if c := tableCounts(t, a.Store.Read()); c["memories"]+c["media"]+c["memories_fts"]+c["tags"] != 0 {
		t.Errorf("rows left: %v", c)
	}
}

// TestCreate_OtherUsersUploadIsNotFound: another user's completed session,
// an incomplete session of one's own and a case variant of one's own id are
// all ErrUploadNotFound.
func TestCreate_OtherUsersUploadIsNotFound(t *testing.T) {
	a := testkit.New(t)
	me := a.CreateUser(t, "me@example.test", store.RoleMember)
	other := a.CreateUser(t, "other@example.test", store.RoleMember)
	completedUpload(t, a, "0196a1b2-0000-7000-8000-00000000000a", other.ID, "image/jpeg", "uploads/2026/01/o.jpg")
	completedUpload(t, a, "0196a1b2-0000-7000-8000-00000000000b", me.ID, "image/jpeg", "uploads/2026/01/m.jpg")
	stamp := store.NewText(store.FormatTime(a.Clock().Now()))
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.ImportUploadSession(ctx, tx, store.UploadSession{ID: "0196a1b2-0000-7000-8000-00000000000c", UserID: me.ID,
			OriginalFilename: "half.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2, ReceivedChunks: 1,
			ReceivedChunkIndices: "[0]", CreatedAt: stamp, UpdatedAt: stamp})
	})
	for _, id := range []string{"0196a1b2-0000-7000-8000-00000000000a", "0196a1b2-0000-7000-8000-00000000000c",
		"0196A1B2-0000-7000-8000-00000000000B"} {
		_, err := create(a, context.Background(), memories.CreateInput{UserID: me.ID, MemoryDate: "2026-01-14", Uploads: []string{id}})
		if !errors.Is(err, memories.ErrUploadNotFound) {
			t.Errorf("upload %s: %v, want ErrUploadNotFound", id, err)
		}
	}
	if c := tableCounts(t, a.Store.Read()); c["memories"]+c["media"] != 0 {
		t.Errorf("rows left: %v", c)
	}
	// The user's own completed session, exactly spelled, is found.
	if _, err := create(a, context.Background(), memories.CreateInput{UserID: me.ID, MemoryDate: "2026-01-14",
		Uploads: []string{"0196a1b2-0000-7000-8000-00000000000b"}}); err != nil {
		t.Errorf("own upload: %v", err)
	}
}

// TestCreate_RefusesAnUnvalidatedDate: the date is the validated Y-m-d;
// anything else is an error before any file is placed.
func TestCreate_RefusesAnUnvalidatedDate(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	spooled := spool(t, a, "1", []byte("a"))
	_, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "10 January 2026",
		Files: []memories.FileRef{{Spooled: spooled, ClientName: "a.png", ClientType: "image/png", Detected: "image/png", Size: 1}}})
	if err == nil {
		t.Fatal("no error")
	}
	if !exists(t, a, spooled) || len(mediaFiles(t, a)) != 0 {
		t.Error("a file was placed")
	}
}

// TestCreate_ReindexesAConstantNumberOfTimes: the clippings of a request
// are indexed with one reindex, not one each, so the work under the write
// lock does not grow with the square of their number.
func TestCreate_ReindexesAConstantNumberOfTimes(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	var clippings []string
	for i := range 25 {
		clippings = append(clippings, fmt.Sprintf("https://example.com/%d", i))
	}
	var inserts int
	ctx := store.ObserveStatements(context.Background(), func(q string) {
		if strings.HasPrefix(q, "INSERT INTO memories_fts") {
			inserts++
		}
	})
	id, err := create(a, ctx, memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Clippings: clippings, NewTags: []string{"sun"}})
	if err != nil {
		t.Fatal(err)
	}
	if inserts > 3 {
		t.Errorf("%d search row inserts for one memory, want at most 3", inserts)
	}
	r, ok, err := store.SearchRowByID(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("search row: %v %v", ok, err)
	}
	if r.ClippingURLs.V != strings.Join(clippings, " ") || r.TagNames.V != "sun" {
		t.Errorf("search row %+v", r)
	}
}

// TestUniqueIDs_LinearAndFirstWins: first occurrences in order, and a
// request with many distinct ids does not take quadratic time (100,000
// took seconds before; PHP's array_unique sorts). The check times 64n ids
// against n on the same machine, so its speed does not matter: linear work
// grows about 64 times, quadratic work 4096 times. Each size keeps its
// fastest run, since noise only adds time, and the check passes as soon as
// those are within 512 times of each other. The wide margin on both sides
// is for shared CI runners under -race, where a 64n map also outgrows the
// caches (8n against n with a 24 times limit failed there at 35 times).
func TestUniqueIDs_LinearAndFirstWins(t *testing.T) {
	if got := memories.UniqueIDs([]int64{3, 1, 3, 2, 1}); !slices.Equal(got, []int64{3, 1, 2}) {
		t.Errorf("UniqueIDs = %v", got)
	}
	distinct := func(n int) []int64 {
		ids := make([]int64, n)
		for i := range ids {
			ids[i] = int64(i)
		}
		return ids
	}
	timed := func(ids []int64) time.Duration {
		start := time.Now()
		if got := memories.UniqueIDs(ids); len(got) != len(ids) {
			t.Fatalf("%d ids of %d", len(got), len(ids))
		}
		return max(time.Since(start), time.Microsecond)
	}
	const n = 1_000
	small, large := distinct(n), distinct(64*n)
	bestSmall, bestLarge := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	for range 7 {
		bestSmall, bestLarge = min(bestSmall, timed(small)), min(bestLarge, timed(large))
		if bestLarge <= 512*bestSmall {
			return
		}
	}
	t.Errorf("UniqueIDs of %d ids took %s at best, %.0f times its %s for %d: not linear", 64*n, bestLarge, float64(bestLarge)/float64(bestSmall), bestSmall, n)
}

// TestCleanup_RacingAttachNeverRemovesALiveFile (D9): the upload cleanup
// and an attach of one expired completed session at once, 200 rounds:
// either the attach wins and a media row names a file that exists, or the
// cleanup wins, the attach is ErrUploadNotFound and the file is gone.
// (Here, not in internal/media, whose tests may not import memories.)
func TestCleanup_RacingAttachNeverRemovesALiveFile(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	ttl := a.Config.Uploads.SessionTTL
	attached, cleaned := 0, 0
	for round := range 200 {
		path := fmt.Sprintf("uploads/2026/01/race-%d.jpg", round)
		s := a.CreateUploadSession(t, testkit.UploadOpts{
			ID: fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", round), UserID: user.ID, OriginalFilename: "p.jpg",
			MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1, Indices: []int64{0},
			CompletedAt: a.Clock().Now().AddDate(0, 0, -8), Path: path, File: []byte("live"),
		})
		// Both start together, each after its own jitter, so either can
		// reach the writer first.
		var createErr, cleanupErr error
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() {
			<-start
			// The cleanup reads the expired list before its Write, so the
			// attach waits longer on average.
			time.Sleep(time.Duration(rand.IntN(3000)) * time.Microsecond)
			_, createErr = create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14",
				Uploads: []string{s.ID}})
		})
		wg.Go(func() {
			<-start
			time.Sleep(time.Duration(rand.IntN(400)) * time.Microsecond)
			_, cleanupErr = a.App.Uploads.Cleanup(context.Background(), ttl)
		})
		close(start)
		wg.Wait()
		if cleanupErr != nil {
			t.Fatalf("round %d: cleanup: %v", round, cleanupErr)
		}
		inUse := count(t, a.Store.Read(), `SELECT count(*) FROM media WHERE path = ?`, path) == 1
		fileThere := exists(t, a, "media/"+path)
		switch {
		case createErr == nil:
			attached++
			if !inUse || !fileThere {
				t.Fatalf("round %d: attached, but media row %v, file %v", round, inUse, fileThere)
			}
		case errors.Is(createErr, memories.ErrUploadNotFound):
			cleaned++
			if inUse || fileThere {
				t.Fatalf("round %d: cleaned up, but media row %v, file %v", round, inUse, fileThere)
			}
		default:
			t.Fatalf("round %d: create: %v", round, createErr)
		}
		if n := count(t, a.Store.Read(), `SELECT count(*) FROM upload_sessions`); n != 0 {
			t.Fatalf("round %d: %d sessions left", round, n)
		}
	}
	t.Logf("%d of 200 rounds attached, %d cleaned up", attached, cleaned)
}
