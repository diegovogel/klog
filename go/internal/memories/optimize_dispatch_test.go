package memories_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/OptimizeMediaJobTest.php's optimization dispatch
// group. PHP fakes the queue and asserts an OptimizeMedia push; Go queues
// the job as a jobs row in the memory's Write (D10), so these read that
// row: kind optimize_media, payload {"media_id":N}, two attempts, queued.

// queuedJob is one jobs row as the tests read it.
type queuedJob struct {
	kind, payload, state string
	maxAttempts          int
}

// jobs reads every jobs row, by id.
func jobs(t *testing.T, a *testkit.App) []queuedJob {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), `SELECT kind, payload, state, max_attempts FROM jobs ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []queuedJob
	for rows.Next() {
		var j queuedJob
		if err := rows.Scan(&j.kind, &j.payload, &j.state, &j.maxAttempts); err != nil {
			t.Fatal(err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// assertDispatched checks that exactly the optimize_media job of m is
// queued.
func assertDispatched(t *testing.T, a *testkit.App, m store.Media) {
	t.Helper()
	want := queuedJob{kind: "optimize_media", payload: fmt.Sprintf(`{"media_id":%d}`, m.ID), state: "queued", maxAttempts: 2}
	if got := jobs(t, a); len(got) != 1 || got[0] != want {
		t.Errorf("jobs %+v, want [%+v]", got, want)
	}
}

// assertNotDispatched checks that no job is queued.
func assertNotDispatched(t *testing.T, a *testkit.App) {
	t.Helper()
	if got := jobs(t, a); len(got) != 0 {
		t.Errorf("jobs %+v, want none", got)
	}
}

func TestOptimizeMediaJob_OptimizationDispatch_DispatchesOptimizeMediaForHEICUploads(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, fakeFile(t, a, "photo.heic", "image/heic", "image/heic"))
	assertDispatched(t, a, rows[0])
}

func TestOptimizeMediaJob_OptimizationDispatch_DispatchesOptimizeMediaForMOVUploads(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, fakeFile(t, a, "video.mov", "video/quicktime", "video/quicktime"))
	assertDispatched(t, a, rows[0])
}

func TestOptimizeMediaJob_OptimizationDispatch_DoesNotDispatchOptimizeMediaForJPEGUploads(t *testing.T) {
	a := testkit.New(t)
	storeForMemory(t, a, imageRef(t, a, "photo.jpg"))
	assertNotDispatched(t, a)
}

func TestOptimizeMediaJob_OptimizationDispatch_DoesNotDispatchOptimizeMediaForMP4Uploads(t *testing.T) {
	a := testkit.New(t)
	storeForMemory(t, a, fakeFile(t, a, "video.mp4", "video/mp4", "video/mp4"))
	assertNotDispatched(t, a)
}

func TestOptimizeMediaJob_OptimizationDispatch_DoesNotDispatchOptimizeMediaForAudioUploads(t *testing.T) {
	a := testkit.New(t)
	storeForMemory(t, a, fakeFile(t, a, "audio.mp3", "audio/mpeg", "audio/mpeg"))
	assertNotDispatched(t, a)
}

func TestOptimizeMediaJob_OptimizationDispatch_SetsProcessingStatusToPendingWhenDispatching(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, fakeFile(t, a, "photo.heic", "image/heic", "image/heic"))
	if rows[0].ProcessingStatus != store.ProcessingPending {
		t.Errorf("processing_status %q, want pending", rows[0].ProcessingStatus)
	}
}

func TestOptimizeMediaJob_OptimizationDispatch_LeavesProcessingStatusAsCompleteForNonOptimizableFiles(t *testing.T) {
	a := testkit.New(t)
	_, rows := storeForMemory(t, a, imageRef(t, a, "photo.jpg"))
	if rows[0].ProcessingStatus != store.ProcessingComplete {
		t.Errorf("processing_status %q, want complete", rows[0].ProcessingStatus)
	}
}

func TestOptimizeMediaJob_OptimizationDispatch_DispatchesForChunkedUploadsViaAttachUploadSessions(t *testing.T) {
	a := testkit.New(t)
	user := a.CreateUser(t, "me@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: user.ID, OriginalFilename: "photo.heic", MimeType: "image/heic", TotalSize: 5000, TotalChunks: 1,
		Indices: []int64{0}, Path: "uploads/2026/03/test-uuid.heic", CompletedAt: a.Clock().Now(),
	})
	if _, err := create(a, context.Background(), memories.CreateInput{UserID: user.ID, MemoryDate: "2026-01-14", Uploads: []string{s.ID}}); err != nil {
		t.Fatal(err)
	}
	rows := mediaRows(t, a)
	if len(rows) != 1 || rows[0].ProcessingStatus != store.ProcessingPending {
		t.Fatalf("media %+v", rows)
	}
	assertDispatched(t, a, rows[0])
}
