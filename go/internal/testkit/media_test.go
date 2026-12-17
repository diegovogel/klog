package testkit_test

import (
	"io/fs"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func wantFile(t *testing.T, fsys interface {
	ReadFile(string) ([]byte, error)
	Stat(string) (fs.FileInfo, error)
}, name, content string) {
	t.Helper()
	b, err := fsys.ReadFile(name)
	if err != nil || string(b) != content {
		t.Fatalf("%s: %q, %v; want %q", name, b, err, content)
	}
	fi, err := fsys.Stat(name)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode %v, %v", name, fi.Mode(), err)
	}
}

// TestCreateMedia_FileAndColumns: the phase 6 options set the columns, and
// MediaFile writes the file at the path with its size.
func TestCreateMedia_FileAndColumns(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	got := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaMime("video/webm", "clip.webm"),
		testkit.MediaFilename("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), testkit.MediaStatus(store.ProcessingFailed),
		testkit.MediaFile([]byte("webm bytes")))
	if got.MimeType != "video/webm" || got.OriginalFilename != "clip.webm" || got.Type != store.MediaVideo ||
		got.Filename != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" || got.Path != "uploads/2026/01/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa.webm" ||
		got.ProcessingStatus != store.ProcessingFailed || got.Size != 10 {
		t.Fatalf("row %+v", got)
	}
	wantFile(t, a.App.Media, got.Path, "webm bytes")
	fi, err := a.App.Media.Stat("uploads/2026/01")
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("folder mode %v, %v", fi.Mode(), err)
	}

	odd := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaMime("application/x-custom", "x.bin"),
		testkit.MediaPath("top.bin"), testkit.MediaFile(nil))
	if odd.MimeType != "application/x-custom" || odd.Type != store.MediaImage || odd.Path != "top.bin" || odd.Size != 0 {
		t.Fatalf("unknown type row %+v", odd)
	}
	wantFile(t, a.App.Media, "top.bin", "")

	plain := a.CreateMedia(t, store.MediableMemory, m.ID)
	if _, err := a.App.Media.Stat(plain.Path); err == nil || plain.Size != 1234567 {
		t.Fatalf("a file was written without MediaFile, or the size changed: %+v", plain)
	}
}

// TestCreateUploadSession_RowAndFiles: defaults, indices, chunk parts, the
// assembled file and completion.
func TestCreateUploadSession_RowAndFiles(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	plain := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID})
	now := store.NewText(store.FormatTime(a.Clock().Now()))
	if plain.OriginalFilename != "video.mp4" || plain.MimeType != "video/mp4" || plain.TotalSize != 5000000 ||
		plain.TotalChunks != 3 || plain.ReceivedChunks != 0 || plain.ReceivedChunkIndices != "[]" || plain.Path.Valid ||
		plain.CompletedAt.Valid || plain.CreatedAt != now || plain.UpdatedAt != now {
		t.Fatalf("defaults %+v", plain)
	}
	if fi, err := a.App.Data.Stat("chunks/" + plain.ID); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("chunk folder %v, %v", fi, err)
	}

	created := a.Clock().Now().Add(-48 * time.Hour)
	done := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, ID: "0190a1b2-0000-7000-8000-0000000000ff", OriginalFilename: "a.jpg", MimeType: "image/jpeg",
		TotalSize: 4, TotalChunks: 2, Indices: []int64{1, 0}, Path: "uploads/2026/01/a.jpg", File: []byte("abcd"),
		CompletedAt: created.Add(time.Hour), CreatedAt: created, Chunks: map[int64][]byte{0: []byte("ab"), 1: []byte("cd")},
	})
	if done.ID != "0190a1b2-0000-7000-8000-0000000000ff" || done.ReceivedChunks != 2 || done.ReceivedChunkIndices != "[1,0]" ||
		done.Path != store.NewText("uploads/2026/01/a.jpg") ||
		done.CompletedAt != store.NewText(store.FormatTime(created.Add(time.Hour))) ||
		done.CreatedAt != store.NewText(store.FormatTime(created)) {
		t.Fatalf("completed %+v", done)
	}
	wantFile(t, a.App.Media, "uploads/2026/01/a.jpg", "abcd")
	wantFile(t, a.App.Data, "chunks/"+done.ID+"/0.part", "ab")
	wantFile(t, a.App.Data, "chunks/"+done.ID+"/1.part", "cd")

	legacy := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, RawIndices: `["0","1"]`, NoChunkFolder: true,
		Path: "uploads/2026/01/nofile.jpg"})
	if legacy.ReceivedChunks != 2 || legacy.ReceivedChunkIndices != `["0","1"]` {
		t.Fatalf("legacy %+v", legacy)
	}
	if _, err := a.App.Data.Stat("chunks/" + legacy.ID); err == nil {
		t.Fatal("NoChunkFolder made the folder")
	}
	if _, err := a.App.Media.Stat("uploads/2026/01/nofile.jpg"); err == nil {
		t.Fatal("a file was written without File")
	}
}
