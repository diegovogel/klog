package web_test

import (
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// TestStoreMemory_WakesTheWorkerAfterACommitWithMedia: a stored memory
// with media (which may have queued optimize_media jobs) nudges the job
// worker; one without media, or a store that fails, does not.
func TestStoreMemory_WakesTheWorkerAfterACommitWithMedia(t *testing.T) {
	a := testkit.New(t)
	a.Clock().Set(storeNow)
	u := a.CreateUser(t, "member@example.test", store.RoleMember)
	var wakes atomic.Int32
	d := a.Deps(t)
	d.JobsWake = func() { wakes.Add(1) }
	srv, err := web.New(d)
	if err != nil {
		t.Fatal(err)
	}
	cl := testkit.NewClient(t, a, srv)
	cl.ActingAs(u)

	cl.Post("/memories", url.Values{"title": {"Words only"}, "memory_date": {"2026-03-13"}}).RedirectsTo("/")
	if n := wakes.Load(); n != 0 {
		t.Errorf("a memory without media woke the worker %d times", n)
	}
	cl.Post("/memories", url.Values{"memory_date": {"2026-03-13"}, "uploads[]": {unknownUpload}}).Status(404)
	if n := wakes.Load(); n != 0 {
		t.Errorf("a failed store woke the worker %d times", n)
	}
	postMultipart(cl, url.Values{"title": {"With a photo"}, "memory_date": {"2026-03-13"}},
		filePart("media[]", "one.jpg", "image/jpeg", sample(t, "jpeg jfif"))).RedirectsTo("/")
	if n := wakes.Load(); n != 1 {
		t.Errorf("a memory with media woke the worker %d times, want 1", n)
	}
}
