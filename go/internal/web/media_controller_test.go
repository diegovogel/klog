package web_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/MediaControllerTest.php, then the golden of
// GET /media/{filename} (media_headers.json) and the Go-only checks of the
// media.show handler.

// mediaPath is route('media.show', $filename).
func mediaPath(filename string) string { return "/media/" + filename }

// memberWithMedia is a signed-in member and one media row of a new memory,
// its file holding body unless body is nil (no file on disk).
func memberWithMedia(t *testing.T, a *testkit.App, body []byte, opts ...testkit.MediaOption) (*testkit.Client, store.Media) {
	t.Helper()
	cl := signedInMember(t, a, "member@example.test")
	if body != nil {
		opts = append(opts, testkit.MediaFile(body))
	}
	return cl, a.CreateMedia(t, store.MediableMemory, a.CreateMemory(t).ID, opts...)
}

// header fails the test unless the response's only value for name is want.
func header(t *testing.T, res *testkit.Response, name, want string) {
	t.Helper()
	if got := res.Header.Values(name); len(got) != 1 || got[0] != want {
		t.Errorf("%s: %q, want %q", name, got, want)
	}
}

func TestMediaController_MediaServing_ServesAMediaFileToAuthenticatedUsers(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-image-content"), testkit.MediaImage())

	res := cl.Get(mediaPath(m.Filename)).Status(http.StatusOK)
	header(t, res, "Content-Type", "image/jpeg")
	if res.Text() != "fake-image-content" {
		t.Errorf("body %q", res.Body)
	}
}

func TestMediaController_MediaServing_RedirectsUnauthenticatedUsersToLogin(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMedia(t, store.MediableMemory, a.CreateMemory(t).ID, testkit.MediaImage(), testkit.MediaFile([]byte("fake-image-content")))

	a.Client(t).Get(mediaPath(m.Filename)).RedirectsTo("/login")
}

func TestMediaController_MediaServing_Returns404ForNonexistentFilename(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")

	res := cl.Get(mediaPath("nonexistent-uuid"), "Accept", jsonAccept).Status(http.StatusNotFound)
	expectMessage(t, res, `No query results for model [App\Models\Media].`)
}

func TestMediaController_MediaServing_Returns404ForSoftDeletedMedia(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-image-content"), testkit.MediaImage(), testkit.MediaTrashed())

	cl.Get(mediaPath(m.Filename)).Status(http.StatusNotFound)
}

func TestMediaController_MediaServing_Returns404WhenFileIsMissingFromDisk(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, nil, testkit.MediaImage())

	res := cl.Get(mediaPath(m.Filename), "Accept", jsonAccept).Status(http.StatusNotFound)
	// abort_unless(…, 404): a plain 404, not the model's.
	expectMessage(t, res, "")
}

func TestMediaController_MediaServing_ServesVideoFilesWithCorrectContentType(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-video-content"), testkit.MediaVideo())

	header(t, cl.Get(mediaPath(m.Filename)).Status(http.StatusOK), "Content-Type", "video/quicktime")
}

func TestMediaController_MediaServing_ServesAudioFilesWithCorrectContentType(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-audio-content"), testkit.MediaAudio())

	header(t, cl.Get(mediaPath(m.Filename)).Status(http.StatusOK), "Content-Type", "audio/mp4")
}

func TestMediaController_MediaServing_IncludesContentDispositionHeaderWithOriginalFilename(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-image-content"), testkit.MediaMime("image/jpeg", "family-photo.jpg"))

	header(t, cl.Get(mediaPath(m.Filename)).Status(http.StatusOK), "Content-Disposition", `inline; filename="family-photo.jpg"`)
}

func TestMediaController_MediaServing_MarksMediaResponsesPrivateSoSharedCachesNeverKeepThem(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte(strings.Repeat("x", 1000)), testkit.MediaVideo())

	header(t, cl.Get(mediaPath(m.Filename)).Status(http.StatusOK), "Cache-Control", "private")
	header(t, cl.Get(mediaPath(m.Filename), "Range", "bytes=0-99").Status(http.StatusPartialContent), "Cache-Control", "private")
}

func TestMediaController_MediaServing_TurnsACarriageReturnOrLineFeedOrNULInTheOriginalFilenameIntoASpace(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-image-content"), testkit.MediaMime("image/jpeg", "a\r\nX-Injected: yes\nb\r\x00.jpg"))

	res := cl.Get(mediaPath(m.Filename)).Status(http.StatusOK)
	header(t, res, "Content-Disposition", `inline; filename="a  X-Injected: yes b  .jpg"`)
	if res.Header.Get("X-Injected") != "" {
		t.Error("the filename added a header")
	}
}

// TestMediaShow_ControlCharactersOnTheWire sends the same name through a
// real server: net/http maps only CR and LF itself, so a NUL would reach
// the client raw unless the handler maps it.
func TestMediaShow_ControlCharactersOnTheWire(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("x"), testkit.MediaMime("image/jpeg", "a\x00b\r\nc.jpg"))
	srv := httptest.NewServer(server(t, a))
	defer srv.Close()

	r := cl.Request(http.MethodGet, mediaPath(m.Filename), nil)
	req, err := http.NewRequest(http.MethodGet, srv.URL+r.URL.Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = r.Header
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if got := res.Header.Get("Content-Disposition"); res.StatusCode != http.StatusOK || got != `inline; filename="a b  c.jpg"` {
		t.Errorf("%d, Content-Disposition %q", res.StatusCode, got)
	}
}

func TestMediaController_MediaServing_FallsBackToApplicationOctetStreamForUnrecognizedMimeTypes(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-content"), testkit.MediaImage(), testkit.MediaMime("application/x-malicious", "sample-image-landscape.jpg"))

	header(t, cl.Get(mediaPath(m.Filename)).Status(http.StatusOK), "Content-Type", "application/octet-stream")
}

func TestMediaController_MediaServing_IncludesAcceptRangesHeaderInNormalResponses(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("fake-image-content"), testkit.MediaImage())

	header(t, cl.Get(mediaPath(m.Filename)).Status(http.StatusOK), "Accept-Ranges", "bytes")
}

func TestMediaController_RangeRequests_ReturnsPartialContentForAValidRange(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte(strings.Repeat("x", 1000)), testkit.MediaVideo())

	res := cl.Get(mediaPath(m.Filename), "Range", "bytes=0-99").Status(http.StatusPartialContent)
	header(t, res, "Content-Length", "100")
	header(t, res, "Content-Range", "bytes 0-99/1000")
	header(t, res, "Accept-Ranges", "bytes")
}

func TestMediaController_RangeRequests_ReturnsTheCorrectByteRangeFromTheMiddleOfAFile(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("abcdefghijklmnopqrstuvwxyz"), testkit.MediaVideo())

	res := cl.Get(mediaPath(m.Filename), "Range", "bytes=10-14").Status(http.StatusPartialContent)
	header(t, res, "Content-Range", "bytes 10-14/26")
	header(t, res, "Content-Length", "5")
	if res.Text() != "klmno" {
		t.Errorf("body %q", res.Body)
	}
}

func TestMediaController_RangeRequests_HandlesOpenEndedRangeRequests(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte(strings.Repeat("x", 500)), testkit.MediaVideo())

	res := cl.Get(mediaPath(m.Filename), "Range", "bytes=200-").Status(http.StatusPartialContent)
	header(t, res, "Content-Length", "300")
	header(t, res, "Content-Range", "bytes 200-499/500")
}

func TestMediaController_RangeRequests_HandlesSuffixRangeRequests(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("abcdefghij"), testkit.MediaVideo())

	res := cl.Get(mediaPath(m.Filename), "Range", "bytes=-3").Status(http.StatusPartialContent)
	header(t, res, "Content-Range", "bytes 7-9/10")
	header(t, res, "Content-Length", "3")
	if res.Text() != "hij" {
		t.Errorf("body %q", res.Body)
	}
}

func TestMediaController_RangeRequests_Returns416ForAnOutOfRangeRequest(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("short"), testkit.MediaVideo())

	cl.Get(mediaPath(m.Filename), "Range", "bytes=999-1999").Status(http.StatusRequestedRangeNotSatisfiable)
}

// mediaHeadersGolden is testdata/golden/media_headers.json, written by
// go/tools/golden/php/media_headers.php.
type mediaHeadersGolden struct {
	Mtime time.Time
	Rows  []struct {
		Key, Filename, Path string
		MimeType            string `json:"mime_type"`
		OriginalFilename    any    `json:"original_filename"`
		File                any
		Trashed             bool
	}
	Responses []struct {
		Name, Method, Path string
		HeadersIn          map[string]string `json:"headers_in"`
		Status             int
		Headers            map[string]string
		Body               any
	}
}

// mediaGoldenDifferences are the media_headers.json cases Go answers
// otherwise, with the reason.
var mediaGoldenDifferences = map[string]string{
	"encoded slash in the filename (json)": "Laravel matches routes against the decoded path, so /media/a%2Fb matches no " +
		"route (\"The route media/a%2Fb could not be found.\"); ServeMux matches the encoded segment and the " +
		"handler answers the model's 404. Both are 404; only the JSON message differs. This is the router's, " +
		"for every route with a parameter, not the handler's (register row D78)",
}

// TestMediaShow_Golden writes the golden's rows and files (each file with
// the golden's time), then sends every case and compares the status, every
// header PHP sent (but Date and the session cookie), the absence of any
// other, and the body.
func TestMediaShow_Golden(t *testing.T) {
	var g mediaHeadersGolden
	golden(t, "media_headers.json", &g)
	if len(g.Rows) < 10 || len(g.Responses) < 30 || g.Mtime.IsZero() {
		t.Fatalf("media_headers.json has %d rows, %d responses, mtime %v", len(g.Rows), len(g.Responses), g.Mtime)
	}
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	memory := a.CreateMemory(t)
	for _, r := range g.Rows {
		opts := []testkit.MediaOption{
			testkit.MediaFilename(r.Filename), testkit.MediaPath(r.Path),
			testkit.MediaMime(r.MimeType, goldenString(t, r.OriginalFilename)),
		}
		if r.File != nil {
			opts = append(opts, testkit.MediaFile([]byte(goldenString(t, r.File))))
		}
		if r.Trashed {
			opts = append(opts, testkit.MediaTrashed())
		}
		a.CreateMedia(t, store.MediableMemory, memory.ID, opts...)
		if r.File != nil {
			if err := a.App.Media.Chtimes(r.Path, g.Mtime, g.Mtime); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range g.Responses {
		t.Run(c.Name, func(t *testing.T) {
			if why, ok := mediaGoldenDifferences[c.Name]; ok {
				t.Skip(why)
			}
			r := cl.Request(c.Method, c.Path, nil)
			for k, v := range c.HeadersIn {
				r.Header.Set(k, v)
			}
			res := cl.Do(r)
			if res.Code != c.Status {
				t.Errorf("status %d, PHP %d", res.Code, c.Status)
			}
			for name, want := range c.Headers {
				if got := res.Header.Values(name); len(got) != 1 || got[0] != want {
					t.Errorf("%s: %q, PHP %q", name, got, want)
				}
			}
			for name := range res.Header {
				if _, ok := c.Headers[name]; !ok && name != "Set-Cookie" && name != "Date" {
					t.Errorf("Go sends %s: %q, which PHP does not", name, res.Header.Values(name))
				}
			}
			if want := goldenString(t, c.Body); res.Text() != want {
				t.Errorf("body %.200q, PHP %.200q", res.Body, want)
			}
		})
	}
}

func TestMediaShow_DuplicateFilenameLowestID(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	memory := a.CreateMemory(t)
	const dup = "0190a1b2-0000-7000-8000-000000000099"
	a.CreateMedia(t, store.MediableMemory, memory.ID, testkit.MediaFilename(dup), testkit.MediaPath("uploads/a.jpg"),
		testkit.MediaFile([]byte("trashed lowest")), testkit.MediaTrashed())
	a.CreateMedia(t, store.MediableMemory, memory.ID, testkit.MediaFilename(dup), testkit.MediaPath("uploads/b.jpg"),
		testkit.MediaMime("image/jpeg", "b.jpg"), testkit.MediaFile([]byte("live lower")))
	a.CreateMedia(t, store.MediableMemory, memory.ID, testkit.MediaFilename(dup), testkit.MediaPath("uploads/c.jpg"),
		testkit.MediaMime("image/jpeg", "c.jpg"), testkit.MediaFile([]byte("live higher")))

	res := cl.Get(mediaPath(dup)).Status(http.StatusOK)
	if res.Text() != "live lower" {
		t.Errorf("body %q, want the lowest live id's file", res.Body)
	}
	header(t, res, "Content-Disposition", `inline; filename="b.jpg"`)
}

func TestMediaShow_SymlinkOutsideRootIs404(t *testing.T) {
	a := testkit.New(t)
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("outside the data folder"), 0o600); err != nil {
		t.Fatal(err)
	}
	cl, m := memberWithMedia(t, a, nil, testkit.MediaImage(), testkit.MediaPath("uploads/link.jpg"))
	if err := a.App.Media.MkdirAll("uploads", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.App.Media.Symlink(outside, "uploads/link.jpg"); err != nil {
		t.Fatal(err)
	}
	res := cl.Get(mediaPath(m.Filename), "Accept", jsonAccept).Status(http.StatusNotFound)
	expectMessage(t, res, "")

	// A folder that is a symlink out of the media folder is refused too.
	if err := a.App.Media.Symlink(filepath.Dir(outside), "away"); err != nil {
		t.Fatal(err)
	}
	m2 := a.CreateMedia(t, store.MediableMemory, m.MediableID, testkit.MediaPath("away/secret.txt"))
	cl.Get(mediaPath(m2.Filename)).Status(http.StatusNotFound)

	// A symlink that stays inside the media folder is followed, as PHP's
	// disk follows it.
	a.CreateMedia(t, store.MediableMemory, m.MediableID, testkit.MediaPath("uploads/real.jpg"), testkit.MediaFile([]byte("inside")))
	if err := a.App.Media.Symlink("real.jpg", "uploads/inner.jpg"); err != nil {
		t.Fatal(err)
	}
	m3 := a.CreateMedia(t, store.MediableMemory, m.MediableID, testkit.MediaPath("uploads/inner.jpg"))
	if res := cl.Get(mediaPath(m3.Filename)).Status(http.StatusOK); res.Text() != "inside" {
		t.Errorf("body %q", res.Body)
	}
}

// TestMediaShow_PathsThatNameNoFile: a stored path that leads out of the
// media folder, names a folder, passes through a file or loops is a 404
// (PHP: a 500 for ".." and for a folder, a 404 for the rest; no code writes
// such a row).
func TestMediaShow_PathsThatNameNoFile(t *testing.T) {
	a := testkit.New(t)
	cl := signedInMember(t, a, "member@example.test")
	memory := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, memory.ID, testkit.MediaPath("uploads/file.jpg"), testkit.MediaFile([]byte("x")))
	if err := a.App.Media.Symlink("loop.jpg", "uploads/loop.jpg"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../database.sqlite", "/etc/passwd", "uploads/../../database.sqlite", "uploads", "uploads/file.jpg/x", "uploads/loop.jpg", strings.Repeat("a", 300) + ".jpg"} {
		m := a.CreateMedia(t, store.MediableMemory, memory.ID, testkit.MediaPath(p))
		cl.Get(mediaPath(m.Filename)).Status(http.StatusNotFound)
	}
}

// TestMediaShow_UnreadableFileIs500: a file the server may not read is an
// error, as BinaryFileResponse throws "File must be readable".
func TestMediaShow_UnreadableFileIs500(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("x"), testkit.MediaImage())
	if err := a.App.Media.Chmod(m.Path, 0); err != nil {
		t.Fatal(err)
	}
	cl.Get(mediaPath(m.Filename)).Status(http.StatusInternalServerError)
}

// readFromRecorder records what reaches ReadFrom, the path net/http's
// response writer takes to sendfile.
type readFromRecorder struct {
	*httptest.ResponseRecorder
	src []io.Reader
}

func (r *readFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.src = append(r.src, src)
	return io.Copy(r.ResponseRecorder.Body, src)
}

// TestMediaShow_SendfileReached: the body is copied through the response
// writer's ReadFrom with the opened file (inside an io.LimitedReader), so
// net/http can send it with sendfile, past every wrapper the pipeline puts
// around the writer.
func TestMediaShow_SendfileReached(t *testing.T) {
	a := testkit.New(t)
	cl, m := memberWithMedia(t, a, []byte("abcdefghij"), testkit.MediaVideo())
	srv := server(t, a)
	for _, rng := range []string{"", "bytes=2-4"} {
		r := cl.Request(http.MethodGet, mediaPath(m.Filename), nil)
		if rng != "" {
			r.Header.Set("Range", rng)
		}
		rec := &readFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		srv.ServeHTTP(rec, r)
		if len(rec.src) != 1 {
			t.Fatalf("%q: ReadFrom called %d times (status %d)", rng, len(rec.src), rec.Code)
		}
		lr, ok := rec.src[0].(*io.LimitedReader)
		if !ok {
			t.Fatalf("%q: ReadFrom got %T", rng, rec.src[0])
		}
		if _, ok := lr.R.(*os.File); !ok {
			t.Errorf("%q: the limited reader wraps %T, not the file", rng, lr.R)
		}
		if want := map[string]string{"": "abcdefghij", "bytes=2-4": "cde"}[rng]; rec.Body.String() != want {
			t.Errorf("%q: body %q", rng, rec.Body)
		}
	}
}
