package web_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/ChunkedUploadTest.php's memory store integration
// group: memories.store attaching completed uploads, which claims each
// session (D9).

// attachedUpload is a completed one-chunk session of the user whose
// assembled file (14 bytes, as createChunkSession's) is on disk.
func attachedUpload(t *testing.T, a *testkit.App, userID int64, path string) store.UploadSession {
	t.Helper()
	return a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: userID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 14, TotalChunks: 1,
		Indices: []int64{0}, CompletedAt: a.Clock().Now(), Path: path, File: []byte("assembled file"),
	})
}

// storeWithUploads posts memories.store with a title and upload ids.
func storeWithUploads(cl *testkit.Client, title string, ids ...string) *testkit.Response {
	return cl.Post("/memories", url.Values{"title": {title}, "memory_date": {"2026-03-13"}, "uploads[]": ids})
}

func TestChunkedUpload_ChunkedUpload_MemoryStoreIntegration_CreatesAMemoryWithPreUploadedFilesViaUploadIDs(t *testing.T) {
	a, cl, u := storeApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "beach.jpg", MimeType: "image/jpeg", TotalSize: 5000, TotalChunks: 1,
		Indices: []int64{0}, CompletedAt: a.Clock().Now(), Path: "uploads/2026/03/test-uuid.jpg", File: []byte("fake image data"),
	})

	storeWithUploads(cl, "Chunked upload memory", s.ID).RedirectsTo("/")

	m := memoryMedia(t, a, soleMemory(t, a).ID)
	if len(m) != 1 {
		t.Fatalf("%d media", len(m))
	}
	if m[0].OriginalFilename != "beach.jpg" || m[0].MimeType != "image/jpeg" || m[0].Path != "uploads/2026/03/test-uuid.jpg" ||
		m[0].Order != 0 {
		t.Errorf("media %+v", m[0])
	}
}

func TestChunkedUpload_ChunkedUpload_MemoryStoreIntegration_RejectsUploadIDsBelongingToAnotherUser(t *testing.T) {
	a, cl, _ := storeApp(t)
	owner := a.CreateUser(t, "owner@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: owner.ID, OriginalFilename: "beach.jpg", MimeType: "image/jpeg", TotalSize: 5000, TotalChunks: 1,
		Indices: []int64{0}, CompletedAt: a.Clock().Now(), Path: "uploads/2026/03/test.jpg",
	})

	storeWithUploads(cl, "Stolen upload", s.ID).Status(http.StatusNotFound)

	if _, ok := uploadSession(t, a, s.ID); !ok {
		t.Error("the owner's session was deleted")
	}
}

func TestChunkedUpload_ChunkedUpload_MemoryStoreIntegration_RejectsIncompleteUploadIDs(t *testing.T) {
	a, cl, u := storeApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "beach.jpg", MimeType: "image/jpeg", TotalSize: 5000, TotalChunks: 2,
		Indices: []int64{0},
	})

	storeWithUploads(cl, "Incomplete upload", s.ID).Status(http.StatusNotFound)

	if _, ok := uploadSession(t, a, s.ID); !ok {
		t.Error("the incomplete session was deleted")
	}
}

func TestChunkedUpload_ChunkedUpload_MemoryStoreIntegration_DeletesTheUploadSessionWhenTheMemoryTakesItsFile(t *testing.T) {
	a, cl, u := storeApp(t)
	s := attachedUpload(t, a, u.ID, "uploads/2026/03/taken.jpg")

	storeWithUploads(cl, "Claimed upload", s.ID).RedirectsTo("/")

	if _, ok := uploadSession(t, a, s.ID); ok {
		t.Error("the session is still there")
	}
	if paths := queryStrings(t, a, `SELECT path FROM media`); len(paths) != 1 || paths[0] != "uploads/2026/03/taken.jpg" {
		t.Errorf("media paths %q", paths)
	}
	if _, err := a.App.Media.Stat("uploads/2026/03/taken.jpg"); err != nil {
		t.Errorf("the file: %v", err)
	}
}

func TestChunkedUpload_ChunkedUpload_MemoryStoreIntegration_RejectsAttachingTheSameUploadToASecondMemory(t *testing.T) {
	a, cl, u := storeApp(t)
	s := attachedUpload(t, a, u.ID, "uploads/2026/03/once.jpg")

	storeWithUploads(cl, "First memory", s.ID).RedirectsTo("/")
	storeWithUploads(cl, "Second memory", s.ID).Status(http.StatusNotFound)

	if n := countRows(t, a, `SELECT count(*) FROM memories`); n != 1 {
		t.Errorf("%d memories", n)
	}
	if n := countRows(t, a, `SELECT count(*) FROM media`); n != 1 {
		t.Errorf("%d media", n)
	}
}

func TestChunkedUpload_ChunkedUpload_MemoryStoreIntegration_Answers404ToACancelAfterTheUploadWasAttachedAndKeepsTheFile(t *testing.T) {
	a, cl, u := storeApp(t)
	s := attachedUpload(t, a, u.ID, "uploads/2026/03/kept.jpg")

	storeWithUploads(cl, "Attached upload", s.ID).RedirectsTo("/")
	cl.DeleteJSON(cancelPath(s.ID)).Status(http.StatusNotFound)

	if _, err := a.App.Media.Stat("uploads/2026/03/kept.jpg"); err != nil {
		t.Errorf("the file: %v", err)
	}
}
