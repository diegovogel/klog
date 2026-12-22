package media_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Failures of the disk, the database and the random source while storing,
// assembling and cancelling: each is an error that leaves no file a row
// does not name.

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("no randomness") }

// breakSessions makes every query of upload_sessions fail.
func breakSessions(t testing.TB, a *testkit.App) {
	t.Helper()
	execSQL(t, a, `ALTER TABLE upload_sessions RENAME TO upload_sessions_broken`)
}

// notRoot skips a test whose failure comes from file permissions.
func notRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
}

// jpegSession is a one-chunk session of 4 bytes.
func jpegSession(t *testing.T, a *testkit.App, u store.User) store.UploadSession {
	t.Helper()
	return a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1})
}

func TestUploads_InitFailures(t *testing.T) {
	in := func(u store.User) media.InitInput {
		return media.InitInput{UserID: u.ID, OriginalFilename: "a.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1}
	}
	t.Run("random source", func(t *testing.T) {
		a, u := upApp(t)
		a.App.Uploads.Rand = failingReader{}
		if _, err := a.App.Uploads.Init(context.Background(), in(u)); err == nil {
			t.Error("no error")
		}
	})
	t.Run("database", func(t *testing.T) {
		a, u := upApp(t)
		breakSessions(t, a)
		if _, err := a.App.Uploads.Init(context.Background(), in(u)); err == nil {
			t.Error("no error")
		}
	})
	t.Run("chunk folder", func(t *testing.T) {
		a, u := upApp(t)
		if err := a.App.Data.RemoveAll("chunks"); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile("chunks", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// PHP's makeDirectory fails quietly and init answers 201: the
		// chunk route makes the folder.
		id, err := a.App.Uploads.Init(context.Background(), in(u))
		if err != nil {
			t.Fatalf("a chunk folder that cannot be made failed init: %v", err)
		}
		if _, ok := a.UploadSession(t, id); !ok {
			t.Error("no row")
		}
		if !strings.Contains(a.Logs(), "chunk folder could not be made") {
			t.Errorf("logs: %s", a.Logs())
		}
	})
}

func TestUploads_ChunkFailures(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		breakSessions(t, a)
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil || errors.Is(err, media.ErrUploadGone) {
			t.Errorf("chunk: %v", err)
		}
	})
	t.Run("chunk folder is a file", func(t *testing.T) {
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1, NoChunkFolder: true})
		if err := a.App.Data.MkdirAll("chunks", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile("chunks/"+s.ID, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
	})
	t.Run("chunk folder unreadable", func(t *testing.T) {
		notRoot(t)
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		if err := a.App.Data.Chmod("chunks/"+s.ID, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.App.Data.Chmod("chunks/"+s.ID, 0o700) })
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
	})
	t.Run("chunk folder cannot be made", func(t *testing.T) {
		notRoot(t)
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1, NoChunkFolder: true})
		if err := a.App.Data.MkdirAll("chunks", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.Chmod("chunks", 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.App.Data.Chmod("chunks", 0o700) })
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
	})
	t.Run("spooled part missing", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		_, err := a.App.Uploads.StoreChunk(context.Background(), media.ChunkInput{Session: s, Spooled: "tmp/missing", Size: 4})
		if err == nil {
			t.Error("no error")
		}
		if got := indicesOf(t, a, s.ID); got != "[]" {
			t.Errorf("indices %s", got)
		}
	})
}

func indicesOf(t testing.TB, a *testkit.App, id string) string {
	t.Helper()
	s, ok := a.UploadSession(t, id)
	if !ok {
		t.Fatalf("session %s is gone", id)
	}
	return s.ReceivedChunkIndices
}

// zeroRand makes every UUID4 the same known name.
const zeroUUID = "00000000-0000-4000-8000-000000000000"

// month is the assembled files' folder under media/ for the app's clock.
func month(a *testkit.App) string { return "uploads/" + a.Clock().Now().UTC().Format("2006/01") }

func TestUploads_AssemblyFailures_Disk(t *testing.T) {
	t.Run("random source", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.Rand = failingReader{}
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
	})
	t.Run("upload folder", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		if err := a.App.Data.RemoveAll("media/uploads"); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile("media/uploads", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
	})
	t.Run("assembly name taken", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.Rand = bytes.NewReader(make([]byte, 64))
		dir := "media/" + month(a)
		if err := a.App.Data.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile(dir+"/"+zeroUUID+".part", []byte("other"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
		if b, _ := a.App.Data.ReadFile(dir + "/" + zeroUUID + ".part"); string(b) != "other" {
			t.Errorf("another file was changed: %q", b)
		}
	})
	t.Run("final name taken by a folder", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.Rand = bytes.NewReader(make([]byte, 64))
		final := "media/" + month(a) + "/" + zeroUUID + ".jpg"
		if err := a.App.Data.MkdirAll(final, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile(final+"/x", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
		if exists(t, a, "media/"+month(a)+"/"+zeroUUID+".part") {
			t.Error("the assembled part is left")
		}
	})
	t.Run("folder sync", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		defer media.SetSyncFolder(func(*os.Root, string) error { return errors.New("sync failed") })()
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil || !strings.Contains(err.Error(), "sync failed") {
			t.Errorf("chunk: %v", err)
		}
		for _, f := range files(t, a) {
			if strings.HasPrefix(f, "media/") {
				t.Errorf("file left: %s", f)
			}
		}
	})
}

func TestUploads_AssemblyFailures_Database(t *testing.T) {
	t.Run("unsupported", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) {
			breakSessions(t, a)
			return "text/plain", nil
		})
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil || errors.Is(err, media.ErrUnsupportedUpload) {
			t.Errorf("chunk: %v", err)
		}
		// The row still records the chunk, so its part stays.
		if f := files(t, a); !slices.Equal(f, []string{"chunks/" + s.ID + "/0.part"}) {
			t.Errorf("files %q", f)
		}
	})
	t.Run("complete", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) {
			breakSessions(t, a)
			return "image/jpeg", nil
		})
		if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
			t.Error("no error")
		}
		// The row still records the chunk, so its part stays.
		if f := files(t, a); !slices.Equal(f, []string{"chunks/" + s.ID + "/0.part"}) {
			t.Errorf("files %q", f)
		}
	})
	t.Run("row deleted during assembly", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) {
			execSQL(t, a, `DELETE FROM upload_sessions WHERE id = ?`, s.ID)
			return "image/jpeg", nil
		})
		if _, err := chunk(t, a, s, 0, []byte("abcd")); !errors.Is(err, media.ErrUploadGone) {
			t.Errorf("chunk: %v", err)
		}
		if f := files(t, a); len(f) != 0 {
			t.Errorf("files %q", f)
		}
	})
}

func TestUploads_CancelFailures(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		breakSessions(t, a)
		if err := a.App.Uploads.Cancel(context.Background(), s); err == nil || errors.Is(err, media.ErrUploadGone) {
			t.Errorf("cancel: %v", err)
		}
	})
	t.Run("assembled path is a folder", func(t *testing.T) {
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{
			UserID: u.ID, TotalSize: 4, TotalChunks: 1, Indices: []int64{0}, CompletedAt: a.Clock().Now(), Path: "uploads/2026/03/dir.mp4",
		})
		if err := a.App.Data.MkdirAll("media/uploads/2026/03/dir.mp4", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile("media/uploads/2026/03/dir.mp4/x", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// PHP's delete() returns false and the cancel answers 204.
		if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
			t.Fatalf("a file that cannot be removed failed the cancel: %v", err)
		}
		if _, ok := a.UploadSession(t, s.ID); ok {
			t.Error("the row is left")
		}
		if !strings.Contains(a.Logs(), "An upload's files could not be removed") {
			t.Errorf("logs: %s", a.Logs())
		}
	})
	t.Run("chunk folder not removable", func(t *testing.T) {
		notRoot(t)
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalSize: 4, TotalChunks: 1})
		sub := "chunks/" + s.ID + "/sub"
		if err := a.App.Data.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile(sub+"/x", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.Chmod(sub, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.App.Data.Chmod(sub, 0o700) })
		a.App.Uploads.Logger = nil // the discarding logger
		if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
			t.Fatalf("a failed chunk folder removal failed the cancel: %v", err)
		}
		if _, ok := a.UploadSession(t, s.ID); ok {
			t.Error("the row is left")
		}
	})
	t.Run("chunk folder not removable is logged", func(t *testing.T) {
		notRoot(t)
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalSize: 4, TotalChunks: 1})
		sub := "chunks/" + s.ID + "/sub"
		if err := a.App.Data.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.WriteFile(sub+"/x", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := a.App.Data.Chmod(sub, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.App.Data.Chmod(sub, 0o700) })
		if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(a.Logs(), "An upload's files could not be removed") {
			t.Errorf("logs: %s", a.Logs())
		}
	})
}

// A failed statement on a session names it and the chunk for the log, and
// leaves both out of the mail, so that one cause is one error mail (D143).
func TestUploads_DatabaseErrorsMailNoSession(t *testing.T) {
	refuse := func(t *testing.T, a *testkit.App, statement string) {
		execSQL(t, a, `CREATE TRIGGER refused BEFORE `+statement+` ON upload_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	}
	check := func(t *testing.T, a *testkit.App, err error, id string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "upload session "+id) {
			t.Fatalf("error: %v", err)
		}
		if m := errorMail(t, a, err); !strings.Contains(m, "refused") || strings.Contains(m, id) {
			t.Errorf("mail: %s", m)
		}
	}
	t.Run("record a chunk", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		refuse(t, a, "UPDATE")
		_, err := chunk(t, a, s, 0, []byte("abcd"))
		check(t, a, err, s.ID)
		if !strings.Contains(err.Error(), ", chunk 0)") {
			t.Errorf("error without the chunk: %v", err)
		}
	})
	t.Run("complete", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		refuse(t, a, "UPDATE OF completed_at")
		_, err := chunk(t, a, s, 0, []byte("abcd"))
		check(t, a, err, s.ID)
	})
	t.Run("unsupported", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) { return "text/plain", nil })
		refuse(t, a, "DELETE")
		_, err := chunk(t, a, s, 0, []byte("abcd"))
		check(t, a, err, s.ID)
	})
	t.Run("cancel", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		refuse(t, a, "DELETE")
		check(t, a, a.App.Uploads.Cancel(context.Background(), s), s.ID)
	})
	t.Run("cleanup", func(t *testing.T) {
		a, u := upApp(t)
		s := jpegSession(t, a, u)
		refuse(t, a, "DELETE")
		a.Clock().Advance(a.Config.Uploads.SessionTTL + time.Hour)
		_, err := a.App.Uploads.Cleanup(context.Background(), a.Config.Uploads.SessionTTL)
		check(t, a, err, s.ID)
	})
}
