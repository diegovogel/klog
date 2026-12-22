package media_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Go tests of media.Uploads (architecture 9.3, D6, D9, D37) and the
// ChunkedUploadTest row no HTTP request can stage.

// fakeSniff reports every assembled file as a JPEG, so tests can send any
// bytes.
func fakeSniff(io.ReaderAt, int64) (string, error) { return "image/jpeg", nil }

// upApp is an app whose uploads sniff every file as a JPEG, and a member.
func upApp(t *testing.T) (*testkit.App, store.User) {
	t.Helper()
	a := testkit.New(t)
	a.App.Uploads.SetSniff(fakeSniff)
	return a, a.CreateUser(t, "uploader@example.test", store.RoleMember)
}

var spoolN atomic.Int64

// spool writes b where the web layer spools a part, and returns its name.
func spool(t testing.TB, a *testkit.App, b []byte) string {
	t.Helper()
	if err := a.App.Data.MkdirAll("tmp/test-spool", 0o700); err != nil {
		t.Fatal(err)
	}
	name := "tmp/test-spool/" + strconv.FormatInt(spoolN.Add(1), 10)
	if err := a.App.Data.WriteFile(name, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// chunk stores b as index of s through Uploads.StoreChunk, as the chunk
// route does after validation.
func chunk(t testing.TB, a *testkit.App, s store.UploadSession, index int64, b []byte) (media.ChunkResult, error) {
	t.Helper()
	return a.App.Uploads.StoreChunk(context.Background(), media.ChunkInput{Session: s, Index: index, Spooled: spool(t, a, b), Size: int64(len(b))})
}

// exists reports whether name is under the data folder.
func exists(t testing.TB, a *testkit.App, name string) bool {
	t.Helper()
	_, err := a.App.Data.Lstat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// files lists every file under data/media and data/chunks.
func files(t testing.TB, a *testkit.App) []string {
	t.Helper()
	var out []string
	for _, top := range []string{"media", "chunks"} {
		err := fs.WalkDir(a.App.Data.FS(), top, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if p == top && errors.Is(err, fs.ErrNotExist) {
					return fs.SkipDir
				}
				return err
			}
			if !d.IsDir() {
				out = append(out, p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(out)
	return out
}

func TestChunkedUpload_ChunkedUpload_Cancel_RemovesNothingWhenAnAttachTookTheSessionWhileTheCancelWaited(t *testing.T) {
	a, u := upApp(t)
	stale := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 14, TotalChunks: 1, Indices: []int64{0},
		CompletedAt: a.Clock().Now(), Path: "uploads/2026/03/claimed.jpg", File: []byte("assembled file"),
		Chunks: map[int64][]byte{0: []byte("part")},
	})
	execSQL(t, a, `DELETE FROM upload_sessions WHERE id = ?`, stale.ID)
	a.CreateMedia(t, store.MediableMemory, a.CreateMemory(t).ID, testkit.MediaImage(), testkit.MediaPath("uploads/2026/03/claimed.jpg"))

	if err := a.App.Uploads.Cancel(context.Background(), stale); !errors.Is(err, media.ErrUploadGone) {
		t.Fatalf("Cancel: %v, want ErrUploadGone", err)
	}
	if !exists(t, a, "media/uploads/2026/03/claimed.jpg") || !exists(t, a, "chunks/"+stale.ID+"/0.part") {
		t.Errorf("files %q", files(t, a))
	}
}

// TestUploads_ChunksStayUntilTheRowStopsNamingThem: assembly keeps the
// parts while the row still records their indices, so a backup taken then
// holds them, and removes them once the row is completed or deleted.
func TestUploads_ChunksStayUntilTheRowStopsNamingThem(t *testing.T) {
	for name, k := range map[string]struct {
		detected string
		want     error
	}{"completed": {"image/jpeg", nil}, "unsupported": {"text/plain", media.ErrUnsupportedUpload}} {
		t.Run(name, func(t *testing.T) {
			a, u := upApp(t)
			s := jpegSession(t, a, u)
			sniffed := false
			a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) {
				sniffed = true
				row, ok := a.UploadSession(t, s.ID)
				if !ok || row.CompletedAt.Valid || row.ReceivedChunks != 1 {
					t.Errorf("the row during assembly: %+v, %v", row, ok)
				}
				if !exists(t, a, "chunks/"+s.ID+"/0.part") {
					t.Error("the part went while the row still records it")
				}
				return k.detected, nil
			})
			if _, err := chunk(t, a, s, 0, []byte("abcd")); !errors.Is(err, k.want) {
				t.Fatalf("chunk: %v", err)
			}
			if !sniffed || exists(t, a, "chunks/"+s.ID) {
				t.Errorf("sniffed %v, files left %q", sniffed, files(t, a))
			}
		})
	}
}

func execSQL(t testing.TB, a *testkit.App, query string, args ...any) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query, args...)
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// TestUploads_OverlappingChunks (D37): 50 goroutines send every index of a
// 10-chunk session twice, with jitter between storing a part and recording
// it. Every index is recorded once, the file is assembled once from the
// right bytes, and every answer is a success or the 409 of a set another
// request completed.
func TestUploads_OverlappingChunks(t *testing.T) {
	a, u := upApp(t)
	var want []byte
	for i := range 10 {
		want = append(want, bytes.Repeat([]byte{byte('a' + i)}, 100)...)
	}
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 1000, TotalChunks: 10})
	a.App.Uploads.SetAfterPartStored(func(string, int64) { time.Sleep(time.Duration(rand.IntN(200)) * time.Microsecond) })

	var wg sync.WaitGroup
	var completes, conflicts atomic.Int32
	for g := range 50 {
		wg.Go(func() {
			for _, i := range []int{g % 10, (g + 5) % 10} {
				res, err := chunk(t, a, s, int64(i), want[i*100:(i+1)*100])
				switch {
				case errors.Is(err, media.ErrUploadComplete):
					conflicts.Add(1)
				case err != nil:
					t.Errorf("chunk %d: %v", i, err)
				case res.Complete:
					completes.Add(1)
				}
			}
		})
	}
	wg.Wait()

	got, _ := a.UploadSession(t, s.ID)
	var indices []int64
	if err := json.Unmarshal([]byte(got.ReceivedChunkIndices), &indices); err != nil {
		t.Fatal(err)
	}
	slices.Sort(indices)
	if got.ReceivedChunks != 10 || !slices.Equal(indices, []int64{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}) {
		t.Errorf("received %d, indices %s", got.ReceivedChunks, got.ReceivedChunkIndices)
	}
	if !got.CompletedAt.Valid {
		t.Fatal("not completed")
	}
	if b, err := a.App.Media.ReadFile(got.Path.V); err != nil || !bytes.Equal(b, want) {
		t.Errorf("assembled file: %v (same %v)", err, bytes.Equal(b, want))
	}
	if f := files(t, a); !slices.Equal(f, []string{"media/" + got.Path.V}) {
		t.Errorf("files %q", f)
	}
	if n := completes.Load(); n != 1 {
		t.Errorf("%d requests answered complete, want 1", n)
	}
	if a.App.Uploads.LockedKeys() != 0 {
		t.Error("lock entries left")
	}
}

// TestUploads_RetriedChunkNotDoubleCounted: the same index sent again
// replaces its part; the declared size counts it once.
func TestUploads_RetriedChunkNotDoubleCounted(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2})

	for range 5 {
		if res, err := chunk(t, a, s, 0, []byte("aaaaaa")); err != nil || res.Received != 1 {
			t.Fatalf("retry: %+v %v", res, err)
		}
	}
	res, err := chunk(t, a, s, 1, []byte("bbbb"))
	if err != nil || !res.Complete {
		t.Fatalf("last: %+v %v", res, err)
	}
	got, _ := a.UploadSession(t, s.ID)
	if b, _ := a.App.Media.ReadFile(got.Path.V); string(b) != "aaaaaabbbb" {
		t.Errorf("assembled %q", b)
	}
}

// TestUploads_ParallelChunksBoundedByTotal (D6): two chunks that together
// exceed the declared size, sent at once: one is stored, the other is the
// 422, never both.
func TestUploads_ParallelChunksBoundedByTotal(t *testing.T) {
	for round := range 50 {
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{
			ID: fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", round), UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2,
		})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() { _, errs[i] = chunk(t, a, s, int64(i), []byte("aaaaaa")) })
		}
		wg.Wait()
		ok, over := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case errors.Is(err, media.ErrChunksExceedSize):
				over++
			default:
				t.Fatal(err)
			}
		}
		if ok != 1 || over != 1 {
			t.Fatalf("round %d: %d stored, %d refused", round, ok, over)
		}
		if f := files(t, a); len(f) != 1 {
			t.Fatalf("round %d: files %q", round, f)
		}
	}
}

// TestUploads_CancelRemovesEverything: the row, the chunk folder and an
// assembled file no media row uses.
func TestUploads_CancelRemovesEverything(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, TotalSize: 4, TotalChunks: 1, Indices: []int64{0}, CompletedAt: a.Clock().Now(),
		Path: "uploads/2026/03/done.mp4", File: []byte("done"), Chunks: map[int64][]byte{0: []byte("left")},
	})
	if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("row left")
	}
	if f := files(t, a); len(f) != 0 || exists(t, a, "chunks/"+s.ID) {
		t.Errorf("files %q", f)
	}
}

// TestUploads_CancelKeepsFileAMediaRowUses (Q5): a trashed media row's
// file stays too.
func TestUploads_CancelKeepsFileAMediaRowUses(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, TotalSize: 4, TotalChunks: 1, Indices: []int64{0}, CompletedAt: a.Clock().Now(),
		Path: "uploads/2026/03/kept.mp4", File: []byte("kept"),
	})
	a.CreateMedia(t, store.MediableMemory, a.CreateMemory(t).ID, testkit.MediaPath("uploads/2026/03/kept.mp4"), testkit.MediaTrashed())
	if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, "media/uploads/2026/03/kept.mp4") {
		t.Error("the file of a trashed media row was removed")
	}
}

// TestUploads_CancelDuringChunkLeavesNoFolder: a cancel that deletes the
// row while a chunk's part is stored but not recorded leaves no chunk
// folder: the chunk removes what it made and is ErrUploadGone.
func TestUploads_CancelDuringChunkLeavesNoFolder(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2, NoChunkFolder: true})
	a.App.Uploads.SetAfterPartStored(func(id string, _ int64) {
		execSQL(t, a, `DELETE FROM upload_sessions WHERE id = ?`, id)
	})
	if _, err := chunk(t, a, s, 0, []byte("aaaa")); !errors.Is(err, media.ErrUploadGone) {
		t.Fatalf("chunk: %v, want ErrUploadGone", err)
	}
	if exists(t, a, "chunks/"+s.ID) {
		t.Error("the chunk folder is left")
	}
}

// TestUploads_ChunkAfterCancelIsKeyless404: a chunk whose bound row a
// cancel deleted before the chunk's lock is ErrUploadGone and stores
// nothing.
func TestUploads_ChunkAfterCancelIsKeyless404(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2})
	if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if _, err := chunk(t, a, s, 0, []byte("aaaa")); !errors.Is(err, media.ErrUploadGone) {
		t.Fatalf("chunk: %v", err)
	}
	if f := files(t, a); len(f) != 0 {
		t.Errorf("files %q", f)
	}
	// A second cancel of the same row is gone too.
	if err := a.App.Uploads.Cancel(context.Background(), s); !errors.Is(err, media.ErrUploadGone) {
		t.Errorf("second cancel: %v", err)
	}
}

// TestUploads_ChunkRecreatesMissingFolder: a session without its chunk
// folder (imported, or the folder removed) gets one, as putFileAs makes it.
func TestUploads_ChunkRecreatesMissingFolder(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2, NoChunkFolder: true})
	if _, err := chunk(t, a, s, 1, []byte("bbbb")); err != nil {
		t.Fatal(err)
	}
	if !exists(t, a, "chunks/"+s.ID+"/1.part") {
		t.Error("no part")
	}
}

// TestUploads_AssemblyAfterCancelRemovesFile: a cancel between the
// completing chunk's lock and its assembly's row update leaves no file.
func TestUploads_AssemblyAfterCancelRemovesFile(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1})
	a.App.Uploads.SetBeforeAssemble(func(id string) {
		if err := a.App.Uploads.Cancel(context.Background(), s); err != nil {
			t.Errorf("cancel: %v", err)
		}
	})
	if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil {
		t.Fatal("the assembly of a cancelled session succeeded")
	}
	if f := files(t, a); len(f) != 0 {
		t.Errorf("files %q", f)
	}
	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the row is back")
	}
}

// TestUploads_AssemblyWaitsForNoBackup: while a backup holds the removals
// lock, the completing chunk still answers at once; the chunk folder's
// removal waits in the queue and runs once the lock is released.
func TestUploads_AssemblyWaitsForNoBackup(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1})
	release, err := config.Flock(context.Background(), a.App.Data, config.FileRemovalsLock, false, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		res, err := chunk(t, a, s, 0, []byte("abcd"))
		if err == nil && !res.Complete {
			err = fmt.Errorf("answer %+v", res)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		release()
		t.Fatal("the completing chunk waited for the backup")
	}
	if p := a.App.Removals.Pending(); !slices.Contains(p, "chunks/"+s.ID) {
		t.Errorf("pending removals %q", p)
	}
	release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.App.Removals.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, "chunks/"+s.ID) {
		t.Error("the chunk folder is left after the backup")
	}
}

// TestUploads_LockTimeout: a chunk and a cancel that wait longer than the
// lock wait fail without touching anything, and a request that ends while
// waiting returns its context's error.
func TestUploads_LockTimeout(t *testing.T) {
	a, u := upApp(t)
	a.App.Uploads.LockWait = 20 * time.Millisecond
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1})
	unlock, err := a.App.Uploads.Lock(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := chunk(t, a, s, 0, []byte("abcd")); err == nil || !strings.Contains(err.Error(), "stayed locked") {
		t.Errorf("chunk: %v", err)
	}
	if err := a.App.Uploads.Cancel(context.Background(), s); err == nil || !strings.Contains(err.Error(), "stayed locked") {
		t.Errorf("cancel: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.App.Uploads.Lock(ctx, s.ID); !errors.Is(err, context.Canceled) {
		t.Errorf("Lock of an ended context: %v", err)
	}
}

// TestUploads_EndedRequestFinishes: a chunk or a cancel whose client left
// (the upload script aborts the chunk and cancels when a file is removed)
// still finishes, as PHP-FPM does, instead of failing with the context's
// error, which the web layer would log at ERROR.
func TestUploads_EndedRequestFinishes(t *testing.T) {
	a, u := upApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 2})
	if _, err := a.App.Uploads.StoreChunk(ctx, media.ChunkInput{Session: s, Index: 0, Spooled: spool(t, a, []byte("ab")), Size: 2}); err != nil {
		t.Fatalf("chunk of an ended request: %v", err)
	}
	res, err := a.App.Uploads.StoreChunk(ctx, media.ChunkInput{Session: s, Index: 1, Spooled: spool(t, a, []byte("cd")), Size: 2})
	if err != nil || !res.Complete {
		t.Fatalf("completing chunk of an ended request: %+v, %v", res, err)
	}
	got, _ := a.UploadSession(t, s.ID)
	if !got.CompletedAt.Valid || !exists(t, a, "media/"+got.Path.V) {
		t.Errorf("not assembled: %+v", got)
	}
	if err := a.App.Uploads.Cancel(ctx, got); err != nil {
		t.Fatalf("cancel of an ended request: %v", err)
	}
	if _, ok := a.UploadSession(t, s.ID); ok || exists(t, a, "media/"+got.Path.V) {
		t.Error("the cancel left the row or the file")
	}
}

// TestUploads_CompleteIs409WithoutWaiting: a session already complete is
// the 409 before the lock, as PHP checks it before blocking, so a chunk
// for it never waits on a request holding the lock.
func TestUploads_CompleteIs409WithoutWaiting(t *testing.T) {
	a, u := upApp(t)
	a.App.Uploads.LockWait = 20 * time.Millisecond
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1, Indices: []int64{0}})
	unlock, err := a.App.Uploads.Lock(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := chunk(t, a, s, 0, []byte("abcd")); !errors.Is(err, media.ErrUploadComplete) {
		t.Errorf("chunk: %v, want ErrUploadComplete", err)
	}
}

// TestUploads_AssembledFile: the assembled file is private (0600) and the
// assembling marker is gone once the row names it.
func TestUploads_AssembledFile(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 1})
	if _, err := chunk(t, a, s, 0, []byte("abcd")); err != nil {
		t.Fatal(err)
	}
	got, _ := a.UploadSession(t, s.ID)
	info, err := a.App.Data.Stat("media/" + got.Path.V)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode %o, want 600", mode)
	}
	if _, ok, err := store.GetKV(context.Background(), a.Store.Read(), store.UploadAssemblingKey(s.ID), a.Clock().Now()); err != nil || ok {
		t.Errorf("assembling marker left (%v)", err)
	}
}

// TestUploads_RefusesUnsafeNames: a session id that is not a UUID, or a
// spooled name outside tmp/, never reaches a path.
func TestUploads_RefusesUnsafeNames(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalSize: 4, TotalChunks: 1})
	bad := s
	bad.ID = "../../etc"
	// Refused for its shape, not as a row the lookup missed.
	if _, err := a.App.Uploads.StoreChunk(context.Background(), media.ChunkInput{Session: bad, Spooled: spool(t, a, []byte("x")), Size: 1}); err == nil || errors.Is(err, media.ErrUploadGone) {
		t.Errorf("chunk of a non-UUID id: %v", err)
	}
	if err := a.App.Uploads.Cancel(context.Background(), bad); err == nil || errors.Is(err, media.ErrUploadGone) {
		t.Errorf("cancel of a non-UUID id: %v", err)
	}
	// A file outside tmp/ that exists is never moved into the chunks.
	if err := a.App.Data.MkdirAll("media", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.App.Data.WriteFile("media/x", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"media/x", "tmp/../media/x", "/tmp/x", ""} {
		if _, err := a.App.Uploads.StoreChunk(context.Background(), media.ChunkInput{Session: s, Spooled: name, Size: 1}); err == nil {
			t.Errorf("spooled %q accepted", name)
		}
	}
	if !exists(t, a, "media/x") || exists(t, a, "chunks/"+s.ID+"/0.part") {
		t.Errorf("files %q", files(t, a))
	}
	// An upper-case id is the same UUID, as the binding accepts it.
	upper := a.CreateUploadSession(t, testkit.UploadOpts{ID: "0190A1B2-0000-7000-8000-0000000000AB", UserID: u.ID, TotalSize: 4, TotalChunks: 2})
	if _, err := chunk(t, a, upper, 0, []byte("ab")); err != nil {
		t.Errorf("upper-case id: %v", err)
	}
}

// TestUploads_Init: the row and its chunk folder.
func TestUploads_Init(t *testing.T) {
	a, u := upApp(t)
	id, err := a.App.Uploads.Init(context.Background(), media.InitInput{UserID: u.ID, OriginalFilename: "a.jpg", MimeType: "image/jpeg", TotalSize: 9, TotalChunks: 2})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := a.UploadSession(t, id)
	if !ok || s.TotalSize != 9 || s.TotalChunks != 2 || s.ReceivedChunkIndices != "[]" || id[14] != '7' {
		t.Errorf("session %+v (found %v)", s, ok)
	}
	if !exists(t, a, "chunks/"+id) {
		t.Error("no chunk folder")
	}
}

// TestUploads_StoredBytesIgnoresOtherEntries: only regular *.part files
// other than the index's own count toward the declared size.
func TestUploads_StoredBytesIgnoresOtherEntries(t *testing.T) {
	a, u := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 6, TotalChunks: 2,
		Chunks: map[int64][]byte{0: []byte("old-and-long")},
	})
	if err := a.App.Data.WriteFile("chunks/"+s.ID+"/notes.txt", bytes.Repeat([]byte("x"), 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.App.Data.Mkdir("chunks/"+s.ID+"/9.part", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := chunk(t, a, s, 0, []byte("aaa")); err != nil {
		t.Fatalf("index 0 replaces its own part: %v", err)
	}
	if _, err := chunk(t, a, s, 1, []byte("bbbb")); !errors.Is(err, media.ErrChunksExceedSize) {
		t.Errorf("index 1: %v", err)
	}
}

// TestUploads_AssemblyFailures: a part missing at assembly is an error
// that leaves no partial file; a sniff failure removes the assembled file
// and keeps the part the row still records.
func TestUploads_AssemblyFailures(t *testing.T) {
	t.Run("missing part", func(t *testing.T) {
		a, u := upApp(t)
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 4, TotalChunks: 2})
		a.App.Uploads.SetBeforeAssemble(func(id string) {
			if err := a.App.Data.Remove("chunks/" + id + "/0.part"); err != nil {
				t.Error(err)
			}
		})
		if _, err := chunk(t, a, s, 0, []byte("ab")); err != nil {
			t.Fatal(err)
		}
		_, err := chunk(t, a, s, 1, []byte("cd"))
		if err == nil || !strings.Contains(err.Error(), s.ID) || !strings.Contains(err.Error(), "part 0: ") {
			t.Fatalf("assembly: %v", err)
		}
		if m := errorMail(t, a, err); strings.Contains(m, s.ID) || !strings.Contains(m, "media: assembling an upload: openat: no such file") {
			t.Errorf("mail: %s", m)
		}
		if f := files(t, a); !slices.Equal(f, []string{"chunks/" + s.ID + "/1.part"}) {
			t.Errorf("files %q", f)
		}
	})
	t.Run("sniff error", func(t *testing.T) {
		a, u := upApp(t)
		a.App.Uploads.SetSniff(func(io.ReaderAt, int64) (string, error) { return "", errors.New("unreadable") })
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg", TotalSize: 2, TotalChunks: 1})
		if _, err := chunk(t, a, s, 0, []byte("ab")); err == nil || !strings.Contains(err.Error(), "unreadable") {
			t.Fatalf("assembly: %v", err)
		}
		if f := files(t, a); !slices.Equal(f, []string{"chunks/" + s.ID + "/0.part"}) {
			t.Errorf("files %q", f)
		}
	})
}

// errorMail is the mail that logging err makes.
func errorMail(t testing.TB, a *testkit.App, err error) string {
	t.Helper()
	a.App.Logger.Error(err.Error(), "err", err)
	mails := a.ErrorMails(t)
	if len(mails) != 1 {
		t.Fatalf("%d error mails", len(mails))
	}
	return mails[0].HTML
}
