package media_test

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The waits and ages PHP uses: block(10) and the seven days of
// UploadCleanupService.
func TestUploads_PHPsDurations(t *testing.T) {
	if media.CompletedUploadTTL != 7*24*time.Hour || media.DefaultUploadLockWait != 10*time.Second {
		t.Errorf("completed uploads live %s, the lock wait is %s", media.CompletedUploadTTL, media.DefaultUploadLockWait)
	}
}

// Parts that come to less than the declared size assemble no file, and the
// last chunk is not taken back: sending it again could not help.
func TestUploads_ShortAssembly(t *testing.T) {
	a, u := upApp(t)
	s := jpegSession(t, a, u)
	_, err := chunk(t, a, s, 0, []byte("abc"))
	if !errors.Is(err, media.ErrSizeMismatch) {
		t.Fatalf("assembly of 3 bytes of 4: %v", err)
	}
	row, ok := a.UploadSession(t, s.ID)
	if !ok || row.ReceivedChunks != 1 || row.CompletedAt.Valid {
		t.Errorf("row %+v, %v", row, ok)
	}
	if f := files(t, a); !slices.Equal(f, []string{"chunks/" + s.ID + "/0.part"}) {
		t.Errorf("files %q", f)
	}
}

// A failed assembly of parts of the right size takes back its last chunk, so
// that sending it again assembles (D146), and leaves the session unlocked.
func TestUploads_FailedAssemblyReopens(t *testing.T) {
	a, u := upApp(t)
	a.App.Uploads.LockWait = time.Second
	s := jpegSession(t, a, u)
	a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) { return "", errors.New("unreadable") })
	// A sniffer that fails is a failure like any other: the chunk is taken
	// back.
	if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
		t.Fatal("no error")
	}
	if row, _ := a.UploadSession(t, s.ID); row.ReceivedChunks != 0 {
		t.Errorf("row %+v", row)
	}
	a.App.Uploads.SetSniff(fakeSniff)
	res, err := chunk(t, a, s, 0, []byte("abcd"))
	if err != nil || !res.Complete {
		t.Errorf("the retry: %+v, %v", res, err)
	}
}

// When the chunk cannot be taken back, that is logged and the assembly's
// error is the one returned.
func TestUploads_FailedReopenIsLogged(t *testing.T) {
	a, u := upApp(t)
	s := jpegSession(t, a, u)
	a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) {
		execSQL(t, a, `CREATE TRIGGER keep BEFORE UPDATE ON upload_sessions BEGIN SELECT RAISE(ABORT, 'kept'); END`)
		return "", errors.New("unreadable")
	})
	if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Fatalf("assembly: %v", err)
	}
	if !strings.Contains(a.Logs(), "could not be reopened after a failed assembly") {
		t.Errorf("logs: %s", a.Logs())
	}
}

// A marker that cannot be dropped fails the Write it is in: nothing is
// committed, so no file is left that a row does not name.
func TestUploads_MarkerStaysWithItsWrite(t *testing.T) {
	for _, detected := range []string{"image/jpeg", "text/plain"} {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) {
			execSQL(t, a, `CREATE TRIGGER keep BEFORE DELETE ON kv BEGIN SELECT RAISE(ABORT, 'kept'); END`)
			return detected, nil
		})
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil || !strings.Contains(err.Error(), "kept") {
			t.Fatalf("%s: %v", detected, err)
		}
		row, ok := a.UploadSession(t, s.ID)
		if !ok || row.CompletedAt.Valid {
			t.Errorf("%s: row %+v, %v", detected, row, ok)
		}
		if f := files(t, a); !slices.Equal(f, []string{"chunks/" + s.ID + "/0.part"}) {
			t.Errorf("%s: files %q", detected, f)
		}
	}
}

// Without knowing whether a media row uses an assembled file, neither a
// cancel nor the cleanup removes it, or the row that names it.
func TestUploads_UnknownUseKeepsTheFile(t *testing.T) {
	setup := func(t *testing.T) (*testkit.App, store.UploadSession) {
		a, u := upApp(t)
		old := a.Clock().Now().Add(-media.CompletedUploadTTL - time.Hour)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, CreatedAt: old, CompletedAt: old,
			Path: "uploads/2026/01/used.jpg", File: []byte("x")})
		execSQL(t, a, `ALTER TABLE media RENAME TO media_broken`)
		return a, s
	}
	kept := func(t *testing.T, a *testkit.App, s store.UploadSession) {
		t.Helper()
		if _, ok := a.UploadSession(t, s.ID); !ok || !exists(t, a, "media/uploads/2026/01/used.jpg") {
			t.Errorf("row kept: %v, files %q", ok, files(t, a))
		}
	}
	t.Run("cancel", func(t *testing.T) {
		a, s := setup(t)
		if err := a.App.Uploads.Cancel(context.Background(), s); err == nil {
			t.Error("no error")
		}
		kept(t, a, s)
	})
	t.Run("cleanup", func(t *testing.T) {
		a, s := setup(t)
		if _, err := a.App.Uploads.Cleanup(context.Background(), time.Hour); err == nil {
			t.Error("no error")
		}
		kept(t, a, s)
	})
}

func TestCleanup_PagesOfOne(t *testing.T) {
	defer media.SetCleanupPage(1)()
	a, u := upApp(t)
	for range 3 {
		a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, CreatedAt: a.Clock().Now().Add(-48 * time.Hour)})
	}
	if r := cleanup(t, a); r.Deleted != 3 {
		t.Errorf("report %+v", r)
	}
}

// Folders are the owner's alone, and a part is named by its index in
// decimal, as PHP names it: a retried chunk replaces its part instead of
// counting twice.
func TestUploads_PartsAndFolders(t *testing.T) {
	a, u := upApp(t)
	id, err := a.App.Uploads.Init(context.Background(), media.InitInput{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 24, TotalChunks: 12})
	if err != nil {
		t.Fatal(err)
	}
	private := func(name string) {
		t.Helper()
		fi, err := a.App.Data.Stat(name)
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", name, fi, err)
		}
	}
	private("chunks/" + id)
	// An imported session may have no folder yet.
	if err := a.App.Data.Remove("chunks/" + id); err != nil {
		t.Fatal(err)
	}
	s, _ := a.UploadSession(t, id)
	// Index 10 and a filler that brings the parts to the declared size: the
	// retry fits only if the part it replaces is not counted.
	for range 2 {
		if _, err := chunk(t, a, s, 10, []byte(strings.Repeat("a", 14))); err != nil {
			t.Fatal(err)
		}
		if _, err := chunk(t, a, s, 0, []byte(strings.Repeat("b", 10))); err != nil {
			t.Fatal(err)
		}
	}
	private("chunks/" + id)
	if !exists(t, a, "chunks/"+id+"/10.part") {
		t.Errorf("files %q", files(t, a))
	}

	one := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1, NoChunkFolder: true})
	if _, err := chunk(t, a, one, 0, []byte("abcd")); err != nil {
		t.Fatalf("a chunk of the whole size, with no folder yet: %v", err)
	}
	private("media/" + month(a))
}
