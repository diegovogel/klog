//go:build unix

package web_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/testkit"
)

// TestMediaShow_FIFOIs404: a FIFO at a media path is PHP's 404 (has() is
// false for it), answered at once. A blocking open would wait for a writer
// and pin the request, its thread and the shutdown drain.
func TestMediaShow_FIFOIs404(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, nil, testkit.MediaImage(), testkit.MediaPath("uploads/pipe.jpg"))
	if err := a.App.Media.MkdirAll("uploads", 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(a.App.Media.Name(), "uploads", "pipe.jpg")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := server(t, a)
	r := cl.Request(http.MethodGet, mediaPath(m.Filename), nil)
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, r)
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusNotFound {
			t.Errorf("status %d, want 404", code)
		}
	case <-time.After(5 * time.Second):
		// Release the blocked open so the test can end.
		if w, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}
		<-done
		t.Fatal("the request blocked on the FIFO")
	}
}

// TestMediaShow_UnsearchableFolderIs404: a file behind a folder the server
// may not search is PHP's 404 (is_file is false), where the file itself
// being unreadable is a 500 (TestMediaShow_UnreadableFileIs500).
func TestMediaShow_UnsearchableFolderIs404(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root searches any folder")
	}
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("x"), testkit.MediaImage(), testkit.MediaPath("locked/file.jpg"))
	if err := a.App.Media.Chmod("locked", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.App.Media.Chmod("locked", 0o700) })
	cl.Get(mediaPath(m.Filename)).Status(http.StatusNotFound)
}
