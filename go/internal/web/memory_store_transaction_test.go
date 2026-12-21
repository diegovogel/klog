package web_test

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of MemoryStoreTransactionTest (D10): the store is one Write, and
// files placed for it are removed when it does not commit. Go queues the
// optimization job in the same Write, so it cannot run before the commit.

const unknownUpload = "9b2f0c3e-5d1a-4c7b-8e6f-0a1b2c3d4e5f"

// storeTransactionUpload is a completed upload session of the user with
// its assembled file on disk.
func storeTransactionUpload(t *testing.T, a *testkit.App, userID int64, id, mime, ext string) string {
	t.Helper()
	path := "uploads/2026/03/" + id + "." + ext
	writeDataFile(t, a, "media/"+path, []byte("fake media data"))
	completedUploadNamed(t, a, id, userID, "photo."+ext, mime, path)
	return path
}

// storeTransactionRowCounts counts the rows of every table a memory store
// writes, the job queue included.
func storeTransactionRowCounts(t *testing.T, a *testkit.App) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"memories", "media", "web_clippings", "memory_tag", "child_memory", "tags", "children", "memories_fts",
		"jobs", "upload_sessions"} {
		out[table] = countRows(t, a, "SELECT count(*) FROM "+table)
	}
	return out
}

// ftsMatch is what SearchService finds for one word without filters: the
// memories whose search row matches its sanitized form, token* (phase 7
// brings the search page; this reads the index it uses).
func ftsMatch(t *testing.T, a *testkit.App, word string) []int64 {
	t.Helper()
	var out []int64
	for _, s := range queryStrings(t, a, `SELECT rowid FROM memories_fts WHERE memories_fts MATCH ? ORDER BY rowid`, word+"*") {
		var id int64
		fmt.Sscan(s, &id)
		out = append(out, id)
	}
	return out
}

// spoolFolders lists what is left in the app's spool folder.
func spoolFolders(t *testing.T, a *testkit.App) []string {
	t.Helper()
	entries, err := fs.ReadDir(a.Data.FS(), a.SpoolDir())
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestMemoryStoreTransaction_MemoryStoreTransaction_LeavesNoRowsBehindWhenAnUploadIdIsUnknown(t *testing.T) {
	a, cl, u := storeApp(t)
	tag := a.CreateTag(t, "Seaside", "seaside", false)
	child := a.CreateChild(t, "Ada", false)
	id := "0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"
	path := storeTransactionUpload(t, a, u.ID, id, "image/jpeg", "jpg")
	before := storeTransactionRowCounts(t, a)

	cl.Post("/memories", url.Values{
		"title": {"Half saved"}, "content": {"<p>Should never be stored</p>"}, "memory_date": {"2026-03-13"},
		"uploads[]": {id, unknownUpload}, "clippings[]": {"https://example.com/article"},
		"tags[]": {fmt.Sprint(tag.ID)}, "new_tags[]": {"Brand new tag"},
		"children[]": {fmt.Sprint(child.ID)}, "new_children[]": {"Brand new child"},
	}).Status(404)

	if after := storeTransactionRowCounts(t, a); !maps.Equal(after, before) {
		t.Errorf("rows %v, before %v", after, before)
	}
	if n := countRows(t, a, `SELECT count(*) FROM memories WHERE title = 'Half saved'`); n != 0 {
		t.Error("the memory was stored")
	}
	if files := uploadedFiles(t, a); !slices.Equal(files, []string{path}) {
		t.Errorf("files %q, want the upload's file only", files)
	}
}

func TestMemoryStoreTransaction_MemoryStoreTransaction_RemovesDirectlyUploadedFilesWhenALaterStepRollsTheMemoryBack(t *testing.T) {
	a, cl, _ := storeApp(t)
	a.FailInserts(t, "web_clippings")
	before := storeTransactionRowCounts(t, a)

	postMultipart(cl, url.Values{"title": {"Files left behind"}, "memory_date": {"2026-03-13"}, "clippings[]": {"https://example.com/article"}},
		filePart("media[]", "one.jpg", "image/jpeg", sample(t, "jpeg jfif")),
		filePart("media[]", "two.png", "image/png", sample(t, "png"))).Status(500)

	if after := storeTransactionRowCounts(t, a); !maps.Equal(after, before) {
		t.Errorf("rows %v, before %v", after, before)
	}
	if files := uploadedFiles(t, a); len(files) != 0 {
		t.Errorf("files %q left behind", files)
	}
	if left := spoolFolders(t, a); len(left) != 0 {
		t.Errorf("spool folders %q left behind", left)
	}
}

func TestMemoryStoreTransaction_MemoryStoreTransaction_KeepsDirectlyUploadedFilesWhenTheMemoryIsStored(t *testing.T) {
	a, cl, _ := storeApp(t)
	postMultipart(cl, url.Values{"title": {"Files kept"}, "memory_date": {"2026-03-13"}},
		filePart("media[]", "one.jpg", "image/jpeg", sample(t, "jpeg jfif"))).RedirectsTo("/")
	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 {
		t.Fatalf("%d media", len(m))
	}
	if files := uploadedFiles(t, a); !slices.Equal(files, []string{m[0].Path}) {
		t.Errorf("files %q, want %q", files, m[0].Path)
	}
	if left := spoolFolders(t, a); len(left) != 0 {
		t.Errorf("spool folders %q left behind", left)
	}
}

// PHP watches the queue for the HEIC's OptimizeMedia job; Go queues it in
// the store's Write, so a rolled-back store leaves no job row. The same
// upload alone then queues one, so the zero is not vacuous.
func TestMemoryStoreTransaction_MemoryStoreTransaction_NeverRunsAnOptimizationJobForAMediaRowThatWasRolledBack(t *testing.T) {
	a, cl, u := storeApp(t)
	id := "0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"
	storeTransactionUpload(t, a, u.ID, id, "image/heic", "heic")

	cl.Post("/memories", url.Values{"title": {"Rolled back"}, "memory_date": {"2026-03-13"}, "uploads[]": {id, unknownUpload}}).Status(404)
	if n := countRows(t, a, `SELECT count(*) FROM jobs`); n != 0 {
		t.Errorf("%d jobs queued", n)
	}
	if n := countRows(t, a, `SELECT count(*) FROM media`); n != 0 {
		t.Errorf("%d media rows", n)
	}

	cl.Post("/memories", url.Values{"title": {"Stored"}, "memory_date": {"2026-03-13"}, "uploads[]": {id}}).RedirectsTo("/")
	if n := countRows(t, a, `SELECT count(*) FROM jobs WHERE state = 'queued'`); n != 1 {
		t.Errorf("%d jobs queued for the stored HEIC, want 1", n)
	}
}

func TestMemoryStoreTransaction_MemoryStoreTransaction_StillStoresAndIndexesEveryPartOfAValidMemory(t *testing.T) {
	a, cl, u := storeApp(t)
	tag := a.CreateTag(t, "Seaside", "seaside", false)
	child := a.CreateChild(t, "Ada", false)
	id := "0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"
	storeTransactionUpload(t, a, u.ID, id, "image/jpeg", "jpg")

	cl.Post("/memories", url.Values{
		"title": {"Lighthouse picnic"}, "content": {"<p>Sandwiches by the water</p>"}, "memory_date": {"2026-03-13"},
		"uploads[]": {id}, "clippings[]": {"https://example.com/lighthouse"},
		"tags[]": {fmt.Sprint(tag.ID)}, "new_tags[]": {"Windy"},
		"children[]": {fmt.Sprint(child.ID)}, "new_children[]": {"Juniper"},
	}).RedirectsTo("/")

	m := soleMemory(t, a)
	if n := len(memoryMedia(t, a, m.ID)); n != 1 {
		t.Errorf("%d media", n)
	}
	if got := queryStrings(t, a, `SELECT url FROM web_clippings WHERE memory_id = ?`, m.ID); !slices.Equal(got, []string{"https://example.com/lighthouse"}) {
		t.Errorf("clippings %q", got)
	}
	if got := memoryTagNames(t, a, m.ID); !slices.Equal(got, []string{"Seaside", "Windy"}) {
		t.Errorf("tags %q", got)
	}
	if got := memoryChildNames(t, a, m.ID); !slices.Equal(got, []string{"Ada", "Juniper"}) {
		t.Errorf("children %q", got)
	}
	if _, ok, err := store.SearchRowByID(context.Background(), a.Store.Read(), m.ID); err != nil || !ok {
		t.Errorf("no search row: %v", err)
	}
	for _, term := range []string{"lighthouse", "sandwiches", "windy", "seaside"} {
		if got := ftsMatch(t, a, term); !slices.Equal(got, []int64{m.ID}) {
			t.Errorf("%s finds %v, want [%d]", term, got, m.ID)
		}
	}
}

// imageOnly is a converter whose image conversion is a test's function;
// a video conversion fails the test.
type imageOnly struct {
	t     *testing.T
	image func(ctx context.Context, in, out string) (media.ImageResult, error)
}

func (c imageOnly) Image(ctx context.Context, in, out string) (media.ImageResult, error) {
	return c.image(ctx, in, out)
}

func (c imageOnly) Video(context.Context, string, string, string) (media.VideoResult, error) {
	c.t.Error("a video conversion ran")
	return media.VideoResult{}, fmt.Errorf("no video here")
}

// PHP mocks convertImage to record DB::transactionLevel(); here the fake
// converter records whether it runs inside a Write, and that the memory
// and its media row are already committed.
func TestMemoryStoreTransaction_MemoryStoreTransaction_RunsTheOptimizationJobOnlyAfterTheMemoryTransactionCommits(t *testing.T) {
	a, cl, u := storeApp(t)
	id := "3a4b5c6d-7e8f-4a0b-9c1d-2e3f4a5b6c7d"
	path := storeTransactionUpload(t, a, u.ID, id, "image/heic", "heic")
	type call struct {
		inWrite   bool
		committed int
	}
	var calls []call
	a.RegisterMediaJobs(imageOnly{t: t, image: func(ctx context.Context, in, out string) (media.ImageResult, error) {
		calls = append(calls, call{store.InWrite(ctx), countRows(t, a,
			`SELECT count(*) FROM media JOIN memories ON memories.id = media.mediable_id WHERE media.path = ? AND memories.title = 'Optimized later'`, path)})
		if err := a.Data.WriteFile(out, []byte("converted"), 0o600); err != nil {
			return media.ImageResult{}, err
		}
		return media.ImageResult{Size: 9}, nil
	}})

	cl.Post("/memories", url.Values{"title": {"Optimized later"}, "memory_date": {"2026-03-13"}, "uploads[]": {id}}).RedirectsTo("/")
	if len(calls) != 0 {
		t.Fatalf("the conversion ran during the request: %+v", calls)
	}
	a.DrainJobs(t)

	if len(calls) != 1 || calls[0].inWrite || calls[0].committed != 1 {
		t.Errorf("calls %+v, want one outside a Write that sees the committed row", calls)
	}
}
