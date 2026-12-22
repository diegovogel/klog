package web_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web"
)

// Ports of tests/Feature/ChunkedUploadTest.php's init, chunk and cancel
// groups (the memory store integration group and the cancel that a stale
// row stages are ported beside the attach and in internal/media).

// chunkPath is route('uploads.chunk', $id); cancelPath route('uploads.cancel').
func chunkPath(id string) string  { return "/uploads/" + id + "/chunk" }
func cancelPath(id string) string { return "/uploads/" + id }

// uploader is a signed-in member and their user row.
func uploader(t *testing.T, a *testkit.App) (*testkit.Client, store.User) {
	t.Helper()
	u := a.CreateUser(t, "uploader@example.test", store.RoleMember)
	cl := a.Client(t)
	cl.ActingAs(u)
	return cl, u
}

// initUpload posts a uploads.init JSON body.
func initUpload(cl *testkit.Client, body map[string]any) *testkit.Response {
	return cl.PostJSON("/uploads/init", body)
}

// onlySession is the one session row, as UploadSession::first() after a
// count of 1.
func onlySession(t *testing.T, a *testkit.App) store.UploadSession {
	t.Helper()
	if n := countRows(t, a, `SELECT count(*) FROM upload_sessions`); n != 1 {
		t.Fatalf("%d upload sessions, want 1", n)
	}
	var id string
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT id FROM upload_sessions`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	s, _ := a.UploadSession(t, id)
	return s
}

// storedFiles lists the files under data/media and data/chunks, as
// Storage::disk('local')->allFiles() lists the PHP app's uploads, sorted.
func storedFiles(t *testing.T, a *testkit.App) []string {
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

// sameFiles fails the test unless the stored files are exactly want.
func sameFiles(t *testing.T, a *testkit.App, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := storedFiles(t, a); !slices.Equal(got, want) {
		t.Errorf("stored files %q, want %q", got, want)
	}
}

// fakeJPEG is a JPEG of a w by h image, as UploadedFile::fake()->image
// makes one.
func fakeJPEG(t testing.TB, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := range w {
		for y := range h {
			img.Set(x, y, color.RGBA{uint8(x * 6), uint8(y * 6), 90, 255})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// chunkAnswer is the chunk route's JSON answer.
type chunkAnswer struct {
	Received int64  `json:"received"`
	Total    int64  `json:"total"`
	Complete bool   `json:"complete"`
	UploadID string `json:"upload_id"`
}

func answer(t *testing.T, res *testkit.Response) chunkAnswer {
	t.Helper()
	var c chunkAnswer
	res.JSON(&c)
	return c
}

// validationErrors fails the test unless res is a 422 whose errors name
// exactly keys, and returns the errors.
func validationErrors(t *testing.T, res *testkit.Response, keys ...string) map[string][]string {
	t.Helper()
	res.Status(http.StatusUnprocessableEntity)
	var body struct {
		Message string              `json:"message"`
		Errors  map[string][]string `json:"errors"`
	}
	res.JSON(&body)
	got := slices.Sorted(maps.Keys(body.Errors))
	slices.Sort(keys)
	if !slices.Equal(got, keys) {
		t.Errorf("errors for %q, want %q (%s)", got, keys, res.Body)
	}
	return body.Errors
}

// exactJSON fails the test unless res's body decodes to the same value as
// want (assertExactJson).
func exactJSON(t *testing.T, res *testkit.Response, want string) {
	t.Helper()
	var got, w any
	res.JSON(&got)
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(w)
	if !bytes.Equal(gb, wb) {
		t.Errorf("body %s, want %s", gb, wb)
	}
}

// indicesOf is the session's received_chunk_indices as JSON numbers.
func indicesOf(t *testing.T, a *testkit.App, id string) string {
	t.Helper()
	s, ok := a.UploadSession(t, id)
	if !ok {
		t.Fatalf("session %s is gone", id)
	}
	return s.ReceivedChunkIndices
}

// waitForLockWaiter waits until a request waits for the session's lock.
func waitForLockWaiter(t *testing.T, a *testkit.App, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for a.App.Uploads.Waiting(id) != 1 {
		if time.Now().After(deadline) {
			t.Fatal("no request waits for the session's lock")
		}
		time.Sleep(time.Millisecond)
	}
}

// holdLock holds the session's lock as another request would, until the
// returned release is called (and at cleanup).
func holdLock(t *testing.T, a *testkit.App, id string) func() {
	t.Helper()
	unlock, err := a.App.Uploads.Lock(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	return unlock
}

// --- init ---

func TestChunkedUpload_ChunkedUpload_Init_CreatesAnUploadSession(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)

	res := initUpload(cl, map[string]any{"original_filename": "beach.jpg", "mime_type": "image/jpeg", "total_size": 5000000, "total_chunks": 3}).Status(http.StatusCreated)
	var body struct {
		UploadID string `json:"upload_id"`
	}
	res.JSON(&body)

	s := onlySession(t, a)
	if body.UploadID != s.ID || s.OriginalFilename != "beach.jpg" || s.MimeType != "image/jpeg" || s.TotalSize != 5000000 ||
		s.TotalChunks != 3 || s.ReceivedChunks != 0 || s.UserID != u.ID {
		t.Errorf("session %+v, answer %q", s, body.UploadID)
	}
	// The answer is exactly {"upload_id": ...}, and the chunk folder exists.
	exactJSON(t, res, `{"upload_id":"`+s.ID+`"}`)
	if fi, err := a.App.Data.Stat("chunks/" + s.ID); err != nil || !fi.IsDir() {
		t.Errorf("chunk folder: %v", err)
	}
}

func TestChunkedUpload_ChunkedUpload_Init_RejectsUnsupportedMIMETypes(t *testing.T) {
	a := testkit.New(t)
	cl, _ := uploader(t, a)

	res := initUpload(cl, map[string]any{"original_filename": "doc.pdf", "mime_type": "application/pdf", "total_size": 1000, "total_chunks": 1})
	validationErrors(t, res, "mime_type")
}

func TestChunkedUpload_ChunkedUpload_Init_StripsCodecParametersFromMIMETypes(t *testing.T) {
	a := testkit.New(t)
	cl, _ := uploader(t, a)

	initUpload(cl, map[string]any{"original_filename": "recording.mp4", "mime_type": "audio/mp4;codecs=mp4a.40.2", "total_size": 50000, "total_chunks": 1}).
		Status(http.StatusCreated)
	if s := onlySession(t, a); s.MimeType != "audio/mp4" {
		t.Errorf("mime type %q", s.MimeType)
	}
}

func TestChunkedUpload_ChunkedUpload_Init_NormalizesTheAudioXM4aTypeMacOSReportsForM4aFiles(t *testing.T) {
	a := testkit.New(t)
	cl, _ := uploader(t, a)

	initUpload(cl, map[string]any{"original_filename": "Voice memo.m4a", "mime_type": "audio/x-m4a", "total_size": 50000, "total_chunks": 1}).
		Status(http.StatusCreated)
	if s := onlySession(t, a); s.MimeType != "audio/mp4" {
		t.Errorf("mime type %q", s.MimeType)
	}
}

func TestChunkedUpload_ChunkedUpload_Init_InfersTheMIMETypeFromTheExtensionWhenTheBrowserReportsNone(t *testing.T) {
	a := testkit.New(t)
	cl, _ := uploader(t, a)

	initUpload(cl, map[string]any{"original_filename": "Voice memo.m4a", "mime_type": "", "total_size": 50000, "total_chunks": 1}).
		Status(http.StatusCreated)
	if s := onlySession(t, a); s.MimeType != "audio/mp4" {
		t.Errorf("mime type %q", s.MimeType)
	}
}

func TestChunkedUpload_ChunkedUpload_Init_ReturnsValidationErrorsInsteadOfCrashingOnNonStringFields(t *testing.T) {
	for _, c := range []struct {
		name    string
		payload map[string]any
		field   string
	}{
		{"array filename with empty type", map[string]any{"original_filename": []string{"a.m4a"}, "mime_type": ""}, "original_filename"},
		{"array filename with missing type", map[string]any{"original_filename": []string{"a.m4a"}, "mime_type": nil}, "original_filename"},
		{"array mime type", map[string]any{"mime_type": []string{"audio/mp4"}}, "mime_type"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			cl, _ := uploader(t, a)
			body := map[string]any{"original_filename": "Voice memo.m4a", "mime_type": "audio/mp4", "total_size": 50000, "total_chunks": 1}
			maps.Copy(body, c.payload)
			res := initUpload(cl, body).Status(http.StatusUnprocessableEntity)
			var got struct{ Errors map[string][]string }
			res.JSON(&got)
			if _, ok := got.Errors[c.field]; !ok {
				t.Errorf("no error for %s: %s", c.field, res.Body)
			}
		})
	}
}

func TestChunkedUpload_ChunkedUpload_Init_RejectsAnEmptyMIMETypeWithAnUnsupportedExtension(t *testing.T) {
	a := testkit.New(t)
	cl, _ := uploader(t, a)

	res := initUpload(cl, map[string]any{"original_filename": "notes.pdf", "mime_type": "", "total_size": 50000, "total_chunks": 1})
	validationErrors(t, res, "mime_type")
}

func TestChunkedUpload_ChunkedUpload_Init_RejectsFilesExceedingTheConfiguredMaxSize(t *testing.T) {
	a := testkit.New(t)
	cl, _ := uploader(t, a)

	maxSize := a.Config.Uploads.MaxFileSize
	res := initUpload(cl, map[string]any{"original_filename": "huge.mp4", "mime_type": "video/mp4", "total_size": maxSize + 1, "total_chunks": 250})
	if errs := validationErrors(t, res, "total_size"); !slices.Equal(errs["total_size"], []string{"Each file must be 500 MB or smaller."}) {
		t.Errorf("message %q", errs["total_size"])
	}
}

func TestChunkedUpload_ChunkedUpload_Init_RequiresAuthentication(t *testing.T) {
	a := testkit.New(t)
	res := initUpload(a.Client(t), map[string]any{"original_filename": "beach.jpg", "mime_type": "image/jpeg", "total_size": 5000, "total_chunks": 1})
	res.Status(http.StatusUnauthorized)
	if n := countRows(t, a, `SELECT count(*) FROM upload_sessions`); n != 0 {
		t.Errorf("%d sessions", n)
	}
}

// --- chunk ---

// videoSession is the PHP tests' 2-chunk video.mp4 session of 4000000
// bytes, created as UploadSession::create (no chunk folder).
func videoSession(t *testing.T, a *testkit.App, userID int64) store.UploadSession {
	t.Helper()
	return a.CreateUploadSession(t, testkit.UploadOpts{UserID: userID, TotalSize: 4000000, TotalChunks: 2, NoChunkFolder: true})
}

// chunkSession is createChunkSession: photo.jpg, image/jpeg.
func chunkSession(t *testing.T, a *testkit.App, o testkit.UploadOpts) store.UploadSession {
	t.Helper()
	o.OriginalFilename, o.MimeType, o.NoChunkFolder = "photo.jpg", "image/jpeg", true
	return a.CreateUploadSession(t, o)
}

func TestChunkedUpload_ChunkedUpload_Chunk_AcceptsAChunkAndStoresIt(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := videoSession(t, a, u.ID)

	res := cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 2000*1024)).Status(http.StatusOK)
	if c := answer(t, res); c.Received != 1 || c.Total != 2 || c.Complete || c.UploadID != s.ID {
		t.Errorf("answer %+v", c)
	}
	exactJSON(t, res, `{"received":1,"total":2,"complete":false,"upload_id":"`+s.ID+`"}`)
	sameFiles(t, a, "chunks/"+s.ID+"/0.part")
}

func TestChunkedUpload_ChunkedUpload_Chunk_IncrementsReceivedChunksCounter(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := videoSession(t, a, u.ID)

	cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 2000*1024)).Status(http.StatusOK)

	got, _ := a.UploadSession(t, s.ID)
	if got.ReceivedChunks != 1 || got.ReceivedChunkIndices != "[0]" {
		t.Errorf("received %d, indices %s", got.ReceivedChunks, got.ReceivedChunkIndices)
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_RecordsNoChunkWhoseWriteFailsAndKeepsTheEarlierCopy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	a := testkit.New(t)
	cl, u := uploader(t, a)
	for _, id := range []string{"0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f", "1d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"} {
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, ID: id, TotalSize: 4000000, TotalChunks: 2})
		dir := filepath.Join(a.Config.DataDir, "chunks", s.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "0.part"), []byte("earlier copy"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

		cl.PostChunk(chunkPath(s.ID), "0", []byte("new copy")).Status(http.StatusInternalServerError)

		if got, _ := a.UploadSession(t, s.ID); got.ReceivedChunkIndices != "[]" && got.ReceivedChunkIndices != "" {
			t.Errorf("indices %s", got.ReceivedChunkIndices)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "0.part")); err != nil || string(b) != "earlier copy" {
			t.Errorf("part %q, %v", b, err)
		}
		if !strings.Contains(a.Logs(), "(upload session "+s.ID+")") || !strings.Contains(a.Logs(), "/0.part") {
			t.Errorf("the log lacks the session and chunk:\n%s", a.Logs())
		}
	}
	// One cause, one mail.
	if mails := a.ErrorMails(t); len(mails) != 1 || !strings.Contains(mails[0].HTML, "media: storing an upload chunk: renameat: permission denied") ||
		strings.Contains(mails[0].HTML, "0d6f7b3e") {
		t.Errorf("%d error mails: %v", len(mails), mails)
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_KeepsTheSessionAndChunkOutOfAStorageErrorMessage(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	// The recorded part's file is gone.
	for _, id := range []string{"0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f", "1d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f"} {
		s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, ID: id, TotalSize: 1000, TotalChunks: 2,
			Indices: []int64{0}, NoChunkFolder: true})
		cl.PostChunk(chunkPath(s.ID), "1", []byte("second")).Status(http.StatusInternalServerError)
		if !strings.Contains(a.Logs(), "(upload session "+s.ID+"): part 0: ") {
			t.Errorf("the log lacks the session and chunk:\n%s", a.Logs())
		}
	}
	mails := a.ErrorMails(t)
	if len(mails) != 1 || !strings.Contains(mails[0].HTML, "media: assembling an upload: openat: no such file or directory") ||
		strings.Contains(mails[0].HTML, "0d6f7b3e") {
		t.Fatalf("%d error mails: %v", len(mails), mails)
	}
	for _, f := range storedFiles(t, a) {
		if strings.HasPrefix(f, "media/") {
			t.Errorf("%s stayed", f)
		}
	}
}

// failingWriter is a disk with no space left.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// A part the server cannot write is its own fault, not a bad request: a 500
// that is logged.
func TestUploads_SpoolWriteFailureIsALogged500(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := videoSession(t, a, u.ID)
	defer web.SetSpoolOutput(func(*os.File) io.Writer { return failingWriter{} })()

	cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 2000*1024)).Status(http.StatusInternalServerError)

	if !strings.Contains(a.Logs(), "web: spool file: no space left on device") {
		t.Errorf("the failed write is not logged: %s", a.Logs())
	}
	sameFiles(t, a)
}

func TestChunkedUpload_ChunkedUpload_Chunk_HandlesDuplicateChunkIndicesIdempotently(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := videoSession(t, a, u.ID)

	cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 2000*1024)).Status(http.StatusOK)
	cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 2000*1024)).Status(http.StatusOK)

	if got, _ := a.UploadSession(t, s.ID); got.ReceivedChunks != 1 {
		t.Errorf("received %d", got.ReceivedChunks)
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_AssemblesTheFileWhenAllChunksAreReceived(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	jpg := fakeJPEG(t, 40, 40)
	half := len(jpg) / 2
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: int64(len(jpg)), TotalChunks: 2})

	cl.PostChunk(chunkPath(s.ID), "0", jpg[:half]).Status(http.StatusOK)
	res := cl.PostChunk(chunkPath(s.ID), "1", jpg[half:]).Status(http.StatusOK)

	if c := answer(t, res); !c.Complete || c.Received != 2 {
		t.Errorf("answer %+v", c)
	}
	got, _ := a.UploadSession(t, s.ID)
	if !got.CompletedAt.Valid || !strings.HasPrefix(got.Path.V, "uploads/") || !strings.HasSuffix(got.Path.V, ".jpg") {
		t.Fatalf("session %+v", got)
	}
	b, err := a.App.Media.ReadFile(got.Path.V)
	if err != nil || !bytes.Equal(b, jpg) {
		t.Errorf("assembled file: %v (same bytes %v)", err, bytes.Equal(b, jpg))
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_RejectsAFileWhoseContentsAreNotASupportedFormatWhateverTypeItClaims(t *testing.T) {
	for _, c := range []struct{ name, contents, claimed string }{
		{"an FFmpeg concat list sent as a QuickTime video", "ffconcat version 1.0\nfile victim.mp4\n", "video/quicktime"},
		{"an HLS playlist sent as a WebM video", "#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10,\nhttp://127.0.0.1/\n#EXT-X-ENDLIST\n", "video/webm"},
		{"an SVG sent as a HEIC photo", `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`, "image/heic"},
		{"an MVG drawing sent as an AVIF photo", "push graphic-context\nviewbox 0 0 1 1\nimage over 0,0 0,0 'text:/etc/passwd'\npop graphic-context\n", "image/avif"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			s, res := uploadSingleChunk(t, a, []byte(c.contents), c.claimed, "clip.mov")

			errs := validationErrors(t, res, "chunk")
			if !slices.ContainsFunc(errs["chunk"], func(m string) bool { return strings.Contains(m, "supported image, video, or audio format") }) {
				t.Errorf("chunk errors %q", errs["chunk"])
			}
			if _, ok := a.UploadSession(t, s.ID); ok {
				t.Error("the session is still there")
			}
			sameFiles(t, a)
		})
	}
}

// uploadSingleChunk uploads contents as the one chunk of a new session of a
// new member (uploadSingleChunk in the PHP test).
func uploadSingleChunk(t *testing.T, a *testkit.App, contents []byte, claimed, filename string) (store.UploadSession, *testkit.Response) {
	t.Helper()
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: filename, MimeType: claimed, TotalSize: int64(len(contents)), TotalChunks: 1, NoChunkFolder: true,
	})
	return s, cl.PostChunk(chunkPath(s.ID), "0", contents)
}

func TestChunkedUpload_ChunkedUpload_Chunk_StoresTheTypeTheContentsShowNotTheOneTheClientClaimed(t *testing.T) {
	a := testkit.New(t)
	jpg := fakeJPEG(t, 20, 20)
	s, res := uploadSingleChunk(t, a, jpg, "image/heic", "photo.heic")

	if c := answer(t, res.Status(http.StatusOK)); !c.Complete {
		t.Errorf("answer %+v", c)
	}
	got, _ := a.UploadSession(t, s.ID)
	if got.MimeType != "image/jpeg" || !strings.HasSuffix(got.Path.V, ".jpg") {
		t.Errorf("session %+v", got)
	}
	if b, err := a.App.Media.ReadFile(got.Path.V); err != nil || !bytes.Equal(b, jpg) {
		t.Errorf("assembled file: %v", err)
	}
	sameFiles(t, a, "media/"+got.Path.V)
}

func TestChunkedUpload_ChunkedUpload_Chunk_KeepsAnAudioClaimForAnAudioOnlyWebMWhichFinfoCallsVideo(t *testing.T) {
	a := testkit.New(t)
	// A WebM EBML header: finfo reads the container, not the tracks.
	webm, _ := hex.DecodeString("1a45dfa39f4286810142f7810142f2810442f381084282847765626d42878104428581021853806701ffffffffffffff")
	s, res := uploadSingleChunk(t, a, webm, "audio/webm", "note.webm")

	res.Status(http.StatusOK)
	got, _ := a.UploadSession(t, s.ID)
	if detected, _ := media.Sniff(bytes.NewReader(webm), int64(len(webm))); detected != "video/webm" {
		t.Errorf("Sniff %q", detected)
	}
	if got.MimeType != "audio/webm" || !strings.HasSuffix(got.Path.V, ".webm") {
		t.Errorf("session %+v", got)
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_RejectsChunksForAnotherUserSession(t *testing.T) {
	a := testkit.New(t)
	owner := a.CreateUser(t, "owner@example.test", store.RoleMember)
	cl, _ := uploader(t, a)
	s := videoSession(t, a, owner.ID)

	res := cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 2000*1024)).Status(http.StatusForbidden)
	expectMessage(t, res, "This action is unauthorized.")
	sameFiles(t, a)
}

func TestChunkedUpload_ChunkedUpload_Chunk_RejectsChunkIndexOutOfRange(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := videoSession(t, a, u.ID)

	res := cl.PostChunk(chunkPath(s.ID), "5", make([]byte, 2000*1024))
	if errs := validationErrors(t, res, "chunk_index"); !slices.Equal(errs["chunk_index"], []string{"The chunk index field must not be greater than 1."}) {
		t.Errorf("message %q", errs["chunk_index"])
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_RejectsChunksForAlreadyCompletedSessions(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 1000, TotalChunks: 1,
		Indices: []int64{0}, CompletedAt: a.Clock().Now(), Path: "uploads/2026/03/test.jpg", NoChunkFolder: true,
	})

	res := cl.PostChunk(chunkPath(s.ID), "0", make([]byte, 1024)).Status(http.StatusConflict)
	exactJSON(t, res, `{"error":"Upload already complete."}`)
}

func TestChunkedUpload_ChunkedUpload_Chunk_RejectsAChunkThatWouldTakeTheStoredPartsPastTheDeclaredSize(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 10, TotalChunks: 2})

	cl.PostChunk(chunkPath(s.ID), "0", []byte("aaaaaa")).Status(http.StatusOK)
	res := cl.PostChunk(chunkPath(s.ID), "1", []byte("bbbbbb")).Status(http.StatusUnprocessableEntity)
	exactJSON(t, res, `{"message":"The uploaded chunks exceed the file's size.","errors":{"chunk":["The uploaded chunks exceed the file's size."]}}`)

	if got, _ := a.UploadSession(t, s.ID); got.ReceivedChunks != 1 {
		t.Errorf("received %d", got.ReceivedChunks)
	}
	sameFiles(t, a, "chunks/"+s.ID+"/0.part")
}

func TestChunkedUpload_ChunkedUpload_Chunk_ReplacesARetriedFirstChunkInsteadOfCountingItsBytesTwice(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	jpg := fakeJPEG(t, 40, 40)
	cut := len(jpg) * 2 / 3
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: int64(len(jpg)), TotalChunks: 2})

	res := cl.PostChunk(chunkPath(s.ID), "0", bytes.Repeat([]byte("x"), cut)).Status(http.StatusOK)
	if c := answer(t, res); c.Received != 1 || c.Complete {
		t.Errorf("first: %+v", c)
	}
	res = cl.PostChunk(chunkPath(s.ID), "0", jpg[:cut]).Status(http.StatusOK)
	if c := answer(t, res); c.Received != 1 || c.Complete {
		t.Errorf("retry: %+v", c)
	}
	res = cl.PostChunk(chunkPath(s.ID), "1", jpg[cut:]).Status(http.StatusOK)
	if c := answer(t, res); c.Received != 2 || !c.Complete {
		t.Errorf("second: %+v", c)
	}

	got, _ := a.UploadSession(t, s.ID)
	if b, err := a.App.Media.ReadFile(got.Path.V); err != nil || !bytes.Equal(b, jpg) {
		t.Errorf("assembled file: %v", err)
	}
	sameFiles(t, a, "media/"+got.Path.V)
}

func TestChunkedUpload_ChunkedUpload_Chunk_CountsAPartAnotherRequestStoredButHasNotRecordedYet(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 10, TotalChunks: 2,
		Chunks: map[int64][]byte{0: []byte("aaaaaa")},
	})

	res := cl.PostChunk(chunkPath(s.ID), "1", []byte("bbbbbb"))
	if errs := validationErrors(t, res, "chunk"); !slices.Equal(errs["chunk"], []string{"The uploaded chunks exceed the file's size."}) {
		t.Errorf("chunk errors %q", errs["chunk"])
	}
	res = cl.PostChunk(chunkPath(s.ID), "1", []byte("bbbb")).Status(http.StatusOK)
	if c := answer(t, res); c.Received != 1 || c.Complete {
		t.Errorf("answer %+v", c)
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_TreatsASignedChunkIndexAsTheSameIndex(t *testing.T) {
	for _, c := range []struct {
		name, index string
		sameAs      string
	}{
		{"a plus sign", "+1", "1"},
		{"a leading space", " 1", "1"},
		{"a trailing space", "1 ", "1"},
		{"a leading newline", "\n1", "1"},
		{"a negative zero", "-0", "0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			cl, u := uploader(t, a)
			s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 12, TotalChunks: 2})

			for _, sent := range []string{c.sameAs, c.index} {
				res := cl.PostChunk(chunkPath(s.ID), sent, []byte("aaaaaa")).Status(http.StatusOK)
				if got := answer(t, res); got.Received != 1 || got.Complete {
					t.Errorf("index %q: %+v", sent, got)
				}
			}
			if got := indicesOf(t, a, s.ID); got != "["+c.sameAs+"]" {
				t.Errorf("indices %s", got)
			}
			sameFiles(t, a, "chunks/"+s.ID+"/"+c.sameAs+".part")
		})
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_ReadsChunkIndicesStoredAsStringsAsTheSameIntegers(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 12, TotalChunks: 3, RawIndices: `["0"]`})

	res := cl.PostChunk(chunkPath(s.ID), "0", []byte("aaaa")).Status(http.StatusOK)
	if got := answer(t, res); got.Received != 1 || got.Complete {
		t.Errorf("index 0: %+v", got)
	}
	res = cl.PostChunk(chunkPath(s.ID), "1", []byte("bbbb")).Status(http.StatusOK)
	if got := answer(t, res); got.Received != 2 || got.Complete {
		t.Errorf("index 1: %+v", got)
	}
	if got := indicesOf(t, a, s.ID); got != "[0,1]" {
		t.Errorf("indices %s", got)
	}
}

// The PHP test completes the row from the model's retrieved event; here the
// row is completed while the request waits for the lock the test holds.
func TestChunkedUpload_ChunkedUpload_Chunk_AnswersA409WhenAnotherRequestCompletesTheSetWhileTheChunkWaitsForItsLock(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 12, TotalChunks: 2})
	release := holdLock(t, a, s.ID)

	done := make(chan *testkit.Response, 1)
	go func() { done <- cl.PostChunk(chunkPath(s.ID), "0", []byte("aaaaaa")) }()
	waitForLockWaiter(t, a, s.ID)
	execSQL(t, a, `UPDATE upload_sessions SET received_chunks = 2, received_chunk_indices = '[0,1]' WHERE id = ?`, s.ID)
	release()

	res := (<-done).Status(http.StatusConflict)
	exactJSON(t, res, `{"error":"Upload already complete."}`)
	sameFiles(t, a)
}

func TestChunkedUpload_ChunkedUpload_Chunk_StoresAndRecordsNothingWhenAnotherRequestHoldsTheSessionLock(t *testing.T) {
	a := testkit.New(t)
	a.App.Uploads.LockWait = 50 * time.Millisecond
	cl, u := uploader(t, a)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 12, TotalChunks: 2})
	holdLock(t, a, s.ID)

	res := cl.PostChunk(chunkPath(s.ID), "0", []byte("aaaaaa")).Status(http.StatusInternalServerError)
	expectMessage(t, res, "Server Error")

	if got := indicesOf(t, a, s.ID); got != "[]" {
		t.Errorf("indices %s", got)
	}
	sameFiles(t, a)
	if !strings.Contains(a.Logs(), "stayed locked by another request") {
		t.Errorf("the timeout is not logged: %s", a.Logs())
	}
}

// The PHP test deletes the row from the model's retrieved event; here it is
// deleted while the request waits for the lock the test holds.
func TestChunkedUpload_ChunkedUpload_Chunk_AnswersA404NamingNoIdWhenTheSessionIsDeletedWhileTheChunkWaitsForItsLock(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 12, TotalChunks: 2})
	release := holdLock(t, a, s.ID)

	done := make(chan *testkit.Response, 1)
	go func() { done <- cl.PostChunk(chunkPath(s.ID), "0", []byte("aaaaaa")) }()
	waitForLockWaiter(t, a, s.ID)
	execSQL(t, a, `DELETE FROM upload_sessions WHERE id = ?`, s.ID)
	release()

	res := (<-done).Status(http.StatusNotFound)
	exactJSON(t, res, `{"message":"No query results for model [App\\Models\\UploadSession]."}`)
	sameFiles(t, a)
}

// --- cancel ---

func TestChunkedUpload_ChunkedUpload_Cancel_DeletesChunksAndSessionOnCancel(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalSize: 4000000, TotalChunks: 2, Chunks: map[int64][]byte{0: []byte("data")}})

	res := cl.DeleteJSON(cancelPath(s.ID)).Status(http.StatusNoContent)
	if len(res.Body) != 0 || res.Header.Get("Content-Type") != "" || res.Header.Get("Cache-Control") != "no-cache, private" {
		t.Errorf("body %q, Content-Type %q, Cache-Control %q", res.Body, res.Header.Get("Content-Type"), res.Header.Get("Cache-Control"))
	}
	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there")
	}
	if _, err := a.App.Data.Stat("chunks/" + s.ID + "/0.part"); err == nil {
		t.Error("the part is still there")
	}
	if _, err := a.App.Data.Stat("chunks/" + s.ID); err == nil {
		t.Error("the chunk folder is still there")
	}
}

func TestChunkedUpload_ChunkedUpload_Cancel_RejectsCancellationOfAnotherUserSession(t *testing.T) {
	a := testkit.New(t)
	owner := a.CreateUser(t, "owner@example.test", store.RoleMember)
	cl, _ := uploader(t, a)
	s := videoSession(t, a, owner.ID)

	res := cl.DeleteJSON(cancelPath(s.ID)).Status(http.StatusForbidden)
	expectMessage(t, res, "This action is unauthorized.")
	if _, ok := a.UploadSession(t, s.ID); !ok {
		t.Error("the session is gone")
	}
}

func TestChunkedUpload_ChunkedUpload_Cancel_LeavesTheSessionAndItsChunksWhenAnotherRequestHoldsTheSessionLock(t *testing.T) {
	a := testkit.New(t)
	a.App.Uploads.LockWait = 50 * time.Millisecond
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 12, TotalChunks: 2,
		Chunks: map[int64][]byte{0: []byte("part")},
	})
	holdLock(t, a, s.ID)

	cl.DeleteJSON(cancelPath(s.ID)).Status(http.StatusInternalServerError)

	if _, ok := a.UploadSession(t, s.ID); !ok {
		t.Error("the session is gone")
	}
	sameFiles(t, a, "chunks/"+s.ID+"/0.part")
}

// TestUploads_CancelAfterRowGoneIs404NamingNoId: a cancel that finds the
// row gone once it holds the lock (an attach or another cancel took it,
// D9) is the 404 whose message names no id, and removes nothing.
func TestUploads_CancelAfterRowGoneIs404NamingNoId(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 12, TotalChunks: 2,
		Chunks: map[int64][]byte{0: []byte("part")},
	})
	release := holdLock(t, a, s.ID)

	done := make(chan *testkit.Response, 1)
	go func() { done <- cl.DeleteJSON(cancelPath(s.ID)) }()
	waitForLockWaiter(t, a, s.ID)
	execSQL(t, a, `DELETE FROM upload_sessions WHERE id = ?`, s.ID)
	release()

	res := (<-done).Status(http.StatusNotFound)
	exactJSON(t, res, `{"message":"No query results for model [App\\Models\\UploadSession]."}`)
	sameFiles(t, a, "chunks/"+s.ID+"/0.part")
}

func TestChunkedUpload_ChunkedUpload_Cancel_KeepsTheFileOfASessionAttachedBeforeClaimsDeletedTheRow(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "photo.jpg", MimeType: "image/jpeg", TotalSize: 14, TotalChunks: 1, Indices: []int64{0},
		CompletedAt: a.Clock().Now(), Path: "uploads/2026/03/attached.jpg", File: []byte("assembled file"), NoChunkFolder: true,
	})
	a.CreateMedia(t, store.MediableMemory, a.CreateMemory(t).ID, testkit.MediaImage(), testkit.MediaPath("uploads/2026/03/attached.jpg"))

	cl.DeleteJSON(cancelPath(s.ID)).Status(http.StatusNoContent)

	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there")
	}
	if _, err := a.App.Media.Stat("uploads/2026/03/attached.jpg"); err != nil {
		t.Errorf("the attached file: %v", err)
	}
}

// --- beyond the PHP tests ---

// TestUploads_OversizedChunkGets422: a chunk over the chunk size is
// spooled to disk, never held in the memory budget, and refused by the max
// rule.
func TestUploads_OversizedChunkGets422(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := videoSession(t, a, u.ID)
	srv := server(t, a)
	cl = testkit.NewClient(t, a, srv)
	cl.ActingAs(u)
	memoryTotal, spoolTotal := srv.Budgets()

	chunk := make([]byte, 3<<20)
	body, ct := testkit.Multipart(
		testkit.Part{Name: "chunk", Filename: "chunk.bin", Body: chunk},
		testkit.Part{Name: "chunk_index", Body: []byte("0")},
	)
	token := cl.Token()
	var memoryHeld, spoolHeld int64
	sampled := false
	r := cl.Request(http.MethodPost, chunkPath(s.ID), &sampleAtEnd{r: bytes.NewReader(body), at: func() {
		memory, spool := srv.Budgets()
		memoryHeld, spoolHeld, sampled = memoryTotal-memory, spoolTotal-spool, true
	}})
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-CSRF-TOKEN", token)
	res := cl.Do(r)

	if errs := validationErrors(t, res, "chunk"); !slices.Equal(errs["chunk"], []string{"The chunk field must not be greater than 2048 kilobytes."}) {
		t.Errorf("chunk errors %q", errs["chunk"])
	}
	if !sampled || memoryHeld >= 64<<10 || spoolHeld < int64(len(chunk)) {
		t.Errorf("while the body was read: memory budget held %d, spool budget %d (sampled %v)", memoryHeld, spoolHeld, sampled)
	}
	if memory, spool := srv.Budgets(); memory != memoryTotal || spool != spoolTotal {
		t.Errorf("budgets not given back: memory %d of %d, spool %d of %d", memory, memoryTotal, spool, spoolTotal)
	}
	sameFiles(t, a)
	if entries, err := a.App.Data.FS().(fs.ReadDirFS).ReadDir(a.App.SpoolDir()); err == nil && len(entries) > 0 {
		t.Errorf("spool folders left: %d", len(entries))
	}
}

// sampleAtEnd calls at once, when its reader is read to its end.
type sampleAtEnd struct {
	r    *bytes.Reader
	at   func()
	done bool
}

func (s *sampleAtEnd) Read(p []byte) (int, error) {
	if s.r.Len() == 0 && !s.done {
		s.done = true
		s.at()
	}
	return s.r.Read(p)
}

func TestChunkedUpload_ChunkedUpload_Chunk_LetsARetryOfTheLastChunkFinishAnAssemblyThatFailed(t *testing.T) {
	for _, failure := range []string{"a part that cannot be read", "a name that cannot be given", "a row that cannot be updated"} {
		t.Run(failure, func(t *testing.T) {
			a := testkit.New(t)
			a.Clock().Set(storeNow)
			cl, u := uploader(t, a)
			jpeg := fakeJPEG(t, 40, 40)
			first, second := jpeg[:(len(jpeg)+1)/2], jpeg[(len(jpeg)+1)/2:]
			s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: int64(len(jpeg)), TotalChunks: 2})
			part0, part1 := "chunks/"+s.ID+"/0.part", "chunks/"+s.ID+"/1.part"
			cl.PostChunk(chunkPath(s.ID), "0", first).Status(http.StatusOK)

			rnd := a.App.Uploads.Rand
			switch failure {
			case "a part that cannot be read":
				if err := a.App.Data.Chmod(part0, 0); err != nil {
					t.Fatal(err)
				}
			case "a name that cannot be given":
				// A known file name, and a folder where the finished file goes.
				a.App.Uploads.Rand = bytes.NewReader(make([]byte, 16))
				taken := filepath.Join(a.Config.DataDir, "media/uploads/2026/03/00000000-0000-4000-8000-000000000000.jpg/in-the-way")
				if err := os.MkdirAll(taken, 0o700); err != nil {
					t.Fatal(err)
				}
			case "a row that cannot be updated":
				execSQL(t, a, `CREATE TRIGGER refused BEFORE UPDATE OF completed_at ON upload_sessions BEGIN SELECT RAISE(ABORT, 'refused'); END`)
			}

			cl.PostChunk(chunkPath(s.ID), "1", second).Status(http.StatusInternalServerError)

			// The chunk is not recorded, and nothing but parts is stored.
			got, _ := a.UploadSession(t, s.ID)
			if got.ReceivedChunks != 1 || got.ReceivedChunkIndices != "[0]" || got.CompletedAt.Valid {
				t.Errorf("row %+v", got)
			}
			sameFiles(t, a, part0, part1)

			switch failure {
			case "a part that cannot be read":
				if err := a.App.Data.Chmod(part0, 0o600); err != nil {
					t.Fatal(err)
				}
			case "a name that cannot be given":
				a.App.Uploads.Rand = rnd
			case "a row that cannot be updated":
				execSQL(t, a, `DROP TRIGGER refused`)
			}

			res := cl.PostChunk(chunkPath(s.ID), "1", second).Status(http.StatusOK)
			if c := answer(t, res); c.Received != 2 || !c.Complete {
				t.Errorf("answer %+v", c)
			}
			got, _ = a.UploadSession(t, s.ID)
			sameFiles(t, a, "media/"+got.Path.V)
			if b, err := os.ReadFile(filepath.Join(a.Config.DataDir, "media", got.Path.V)); err != nil || !bytes.Equal(b, jpeg) {
				t.Errorf("the assembled file is %d bytes (%v), want %d", len(b), err, len(jpeg))
			}
		})
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_NamesNoSizeInTheErrorOfAnAssembledFileOfTheWrongSize(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	// The client chooses both sizes: every try is one mail.
	for id, size := range map[string]int64{"0d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f": 10, "1d6f7b3e-1c2a-4b5d-8e9f-0a1b2c3d4e5f": 11} {
		s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, ID: id, TotalSize: size, TotalChunks: 1})
		cl.PostChunk(chunkPath(s.ID), "0", []byte("abcd")).Status(http.StatusInternalServerError)
		if want := fmt.Sprintf("Assembled file size mismatch: expected %d, got 4 (upload session %s)", size, id); !strings.Contains(a.Logs(), want) {
			t.Errorf("the log lacks %q:\n%s", want, a.Logs())
		}
	}
	mails := a.ErrorMails(t)
	if len(mails) != 1 || !strings.HasSuffix(mails[0].Subject, "Error: Assembled file size mismatch") ||
		strings.Contains(mails[0].HTML, "expected") || strings.Contains(mails[0].HTML, "0d6f7b3e") || strings.Contains(mails[0].HTML, "1d6f7b3e") {
		t.Errorf("%d error mails: %v", len(mails), mails)
	}
}

func TestChunkedUpload_ChunkedUpload_Chunk_AnswersAResendOfAShortSetWithoutAssemblingItAgain(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: 10, TotalChunks: 2})

	cl.PostChunk(chunkPath(s.ID), "0", []byte("abcd")).Status(http.StatusOK)
	cl.PostChunk(chunkPath(s.ID), "1", []byte("efgh")).Status(http.StatusInternalServerError)
	// Taking the index back would let an empty chunk assemble the file again and again.
	cl.PostChunk(chunkPath(s.ID), "1", []byte("")).Status(http.StatusConflict)

	if n := strings.Count(a.Logs(), `"msg":"Assembled file size mismatch: expected 10, got 8`); n != 1 {
		t.Errorf("%d assemblies logged:\n%s", n, a.Logs())
	}
	if got, _ := a.UploadSession(t, s.ID); got.ReceivedChunkIndices != "[0,1]" {
		t.Errorf("indices %s", got.ReceivedChunkIndices)
	}
	sameFiles(t, a, "chunks/"+s.ID+"/0.part", "chunks/"+s.ID+"/1.part")
}

func TestChunkedUpload_ChunkedUpload_Chunk_AnswersAResendOfAFileTheTypeDetectorFailsOnWithoutAssemblingItAgain(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	// Empty ID3 tags, more than finfo follows.
	tags := bytes.Repeat([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), 60)
	head, last := tags[:len(tags)-1], tags[len(tags)-1:]
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: int64(len(tags)), TotalChunks: 2})

	cl.PostChunk(chunkPath(s.ID), "0", head).Status(http.StatusOK)
	cl.PostChunk(chunkPath(s.ID), "1", last).Status(http.StatusInternalServerError)
	cl.PostChunk(chunkPath(s.ID), "1", last).Status(http.StatusConflict)

	if mails := a.ErrorMails(t); len(mails) != 1 || !strings.Contains(mails[0].HTML, "indirect count") {
		t.Errorf("%d error mails: %v", len(mails), mails)
	}
	if got, _ := a.UploadSession(t, s.ID); got.ReceivedChunkIndices != "[0,1]" {
		t.Errorf("indices %s", got.ReceivedChunkIndices)
	}
	sameFiles(t, a, "chunks/"+s.ID+"/0.part", "chunks/"+s.ID+"/1.part")
}

func TestChunkedUpload_ChunkedUpload_Chunk_ReportsTheErrorOfAnAssemblyWhoseChunkCannotBeTakenBack(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	jpeg := fakeJPEG(t, 40, 40)
	s := chunkSession(t, a, testkit.UploadOpts{UserID: u.ID, TotalSize: int64(len(jpeg)), TotalChunks: 1})
	execSQL(t, a, `CREATE TRIGGER stuck BEFORE UPDATE OF completed_at ON upload_sessions BEGIN SELECT RAISE(ABORT, 'no completion'); END`)
	execSQL(t, a, `CREATE TRIGGER refused BEFORE UPDATE ON upload_sessions WHEN NEW.received_chunks < OLD.received_chunks BEGIN SELECT RAISE(ABORT, 'refused'); END`)

	cl.PostChunk(chunkPath(s.ID), "0", jpeg).Status(http.StatusInternalServerError)

	if mails := a.ErrorMails(t); len(mails) != 1 || !strings.Contains(mails[0].HTML, "no completion") {
		t.Errorf("%d error mails: %v", len(mails), mails)
	}
	if !strings.Contains(a.Logs(), "An upload could not be reopened after a failed assembly") {
		t.Errorf("logs: %s", a.Logs())
	}
	if got, _ := a.UploadSession(t, s.ID); got.ReceivedChunkIndices != "[0]" {
		t.Errorf("indices %s", got.ReceivedChunkIndices)
	}
}

// TestUploads_UnsupportedThen404AndNoFile: contents no rule accepts delete
// the session with every file, so the next chunk is the binding's 404.
func TestUploads_UnsupportedThen404AndNoFile(t *testing.T) {
	a := testkit.New(t)
	cl, u := uploader(t, a)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"/>`)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, OriginalFilename: "p.heic", MimeType: "image/heic", TotalSize: int64(len(svg)), TotalChunks: 1})

	validationErrors(t, cl.PostChunk(chunkPath(s.ID), "0", svg), "chunk")
	sameFiles(t, a)
	if _, err := a.App.Data.Stat("chunks/" + s.ID); err == nil {
		t.Error("the chunk folder is still there")
	}

	res := cl.PostChunk(chunkPath(s.ID), "0", svg).Status(http.StatusNotFound)
	expectMessage(t, res, `No query results for model [App\Models\UploadSession] `+s.ID)
}

// TestUploads_InitForm runs every uploads.init case of validation.json
// through prepareForValidation and the rules: the mime type prepared from
// the cleaned submission and the errors are PHP's.
func TestUploads_InitForm(t *testing.T) {
	var g struct {
		Forms map[string]struct {
			Cases []struct {
				Name   string
				Raw    validate.Input
				Input  validate.Input
				Errors validate.Errors
			}
		}
	}
	golden(t, "validation.json", &g)
	form := g.Forms["uploads.init"]
	if len(form.Cases) == 0 {
		t.Fatal(`validation.json has no "uploads.init" form`)
	}
	for _, c := range form.Cases {
		t.Run(c.Name, func(t *testing.T) {
			in := web.PrepareInitUpload(validate.Clean(c.Raw))
			got, _ := in.Get("mime_type")
			want, _ := c.Input.Get("mime_type")
			if gj, wj := mustJSON(t, got), mustJSON(t, want); gj != wj {
				t.Errorf("mime_type %s, want %s", gj, wj)
			}
			// The rules run over the golden's input, whose numbers are as PHP
			// decoded them; preparing it again changes nothing.
			_, err := web.ParseInitUpload(web.PrepareInitUpload(c.Input), 500<<20)
			var ve *web.ValidationError
			switch {
			case c.Errors.Empty() && err != nil:
				t.Errorf("valid input refused: %v", err)
			case !c.Errors.Empty() && !errors.As(err, &ve):
				t.Errorf("got %v, want a validation error", err)
			case ve != nil:
				if gj, wj := mustJSON(t, ve.Errors), mustJSON(t, c.Errors); gj != wj {
					t.Errorf("errors %s\nwant %s", gj, wj)
				}
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestUploads_CancelRacingAttachNeverRemovesALiveFile (D9): a cancel and a
// memory store of one completed upload at once, 200 rounds: either the
// store is a 404 and the file is gone, or a media row names a file that
// exists and the cancel is a 404.
func TestUploads_CancelRacingAttachNeverRemovesALiveFile(t *testing.T) {
	a, storer, u := storeApp(t)
	canceller := a.Client(t)
	canceller.ActingAs(u)
	completed := func(round int) (string, string) {
		path := fmt.Sprintf("uploads/2026/03/race-%d.jpg", round)
		s := a.CreateUploadSession(t, testkit.UploadOpts{
			ID: fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", round), UserID: u.ID, OriginalFilename: "p.jpg", MimeType: "image/jpeg",
			TotalSize: 4, TotalChunks: 1, Indices: []int64{0}, CompletedAt: a.Clock().Now(), Path: path, File: []byte("live"),
		})
		return s.ID, path
	}
	attach := func(id string) *testkit.Response {
		return storer.Post("/memories", url.Values{"memory_date": {"2026-03-01"}, "uploads[]": {id}}, "Accept", jsonAccept)
	}
	attached := 0
	for round := range 200 {
		id, path := completed(round)
		var stored, cancelled *testkit.Response
		var wg sync.WaitGroup
		wg.Go(func() { stored = attach(id) })
		wg.Go(func() { cancelled = canceller.DeleteJSON(cancelPath(id)) })
		wg.Wait()
		inUse := countRows(t, a, `SELECT count(*) FROM media WHERE path = ?`, path) == 1
		_, statErr := a.App.Media.Stat(path)
		switch {
		case stored.Code == http.StatusFound && cancelled.Code == http.StatusNotFound:
			attached++
			if !inUse || statErr != nil {
				t.Fatalf("round %d: attached, but media row %v, file %v", round, inUse, statErr)
			}
		case stored.Code == http.StatusNotFound && cancelled.Code == http.StatusNoContent:
			if inUse || statErr == nil {
				t.Fatalf("round %d: cancelled, but media row %v, file %v", round, inUse, statErr)
			}
		default:
			t.Fatalf("round %d: store %d, cancel %d", round, stored.Code, cancelled.Code)
		}
	}
	t.Logf("%d of 200 rounds attached", attached)
}
