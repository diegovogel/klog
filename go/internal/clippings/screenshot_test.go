package clippings_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The capture and its storage (ScreenshotService and
// MediaStorageService::storeScreenshotForClipping). testkit's browser fetches
// the page through the capture's proxy, from the fake internet.

type shots struct {
	app      *testkit.App
	browser  *testkit.Browser
	internet *testkit.Internet
}

func newShots(t *testing.T) *shots {
	t.Helper()
	internet := testkit.NewInternet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(w, "<title>Page</title><body><p>Page</p></body>")
	}))
	internet.Set("example.com", "93.184.215.14")
	browser := testkit.NewBrowser()
	return &shots{
		app:     testkit.New(t, testkit.WithInternet(internet), testkit.WithBrowser(browser)),
		browser: browser, internet: internet,
	}
}

// saves makes the browser write picture.
func (s *shots) saves(picture []byte) {
	s.browser.Capture = func(_ context.Context, shot clippings.Shot) error {
		_, err := shot.Out.Write(picture)
		return err
	}
}

// saveBytes makes the browser write a file of n bytes.
func (s *shots) saveBytes(n int64) {
	s.browser.Capture = func(_ context.Context, shot clippings.Shot) error {
		return shot.Out.(*os.File).Truncate(n)
	}
}

func (s *shots) capture(t *testing.T, url string, refuseErrorPage bool) (file string, done func(), err error) {
	t.Helper()
	return s.app.Screenshotter().Capture(context.Background(), url, refuseErrorPage)
}

// folders are the capture folders left in the work folder.
func (s *shots) folders(t *testing.T) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.app.Config.DataDir, s.app.Tmp, "chromium"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return entries
}

// wantFailed checks that a capture failed with message and left nothing.
func (s *shots) wantFailed(t *testing.T, done func(), err error, message string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), message) {
		t.Errorf("err %v, want %q", err, message)
	}
	if done != nil {
		t.Error("a failed capture has something to remove")
	}
	if left := s.folders(t); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestScreenshotService_PercentEncodesWhatTheBrowserLibraryWouldRefuse(t *testing.T) {
	s := newShots(t)
	s.saves(testkit.PNG())
	_, done, err := s.capture(t, "http://example.com/wiki/Z\u00fcrich?q=\u00fc&a[]=%C3%BC", false)
	if err != nil {
		t.Fatal(err)
	}
	done()
	if got := s.browser.Shots(); len(got) != 1 || got[0].URL != "http://example.com/wiki/Z%C3%BCrich?q=%C3%BC&a[]=%C3%BC" {
		t.Errorf("shots %v", got)
	}
}

func TestScreenshotService_Capture_WhenTheBrowserSavesAScreenshot_ReturnsItWhenTheProxyRefusedNoPage(t *testing.T) {
	s := newShots(t)
	file, done, err := s.capture(t, "http://example.com/", false)
	if err != nil {
		t.Fatal(err)
	}
	picture, err := s.app.Data.ReadFile(file)
	if err != nil || !bytes.Equal(picture, testkit.PNG()) {
		t.Errorf("file %q: %v", picture, err)
	}
	// The browser was given a folder of its own, empty but for what it made.
	shot := s.browser.Shots()[0]
	if !strings.HasPrefix(shot.Dir, filepath.Join(s.app.Config.DataDir, s.app.Tmp, "chromium")) || shot.Plain || shot.RefuseErrorPage {
		t.Errorf("shot %+v", shot)
	}
	if _, err := net.DialTimeout("tcp", shot.Proxy, time.Second); err == nil {
		t.Error("the capture proxy is still listening")
	}
	done()
	if left := s.folders(t); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

// visit asks the proxy for a page, as a browser that was sent there does.
func visit(t *testing.T, proxy, page string) {
	t.Helper()
	transport := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy}), DisableKeepAlives: true}
	req, err := http.NewRequest(http.MethodGet, page, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	res, err := (&http.Client{Transport: transport, Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
}

func TestScreenshotService_Capture_WhenTheBrowserSavesAScreenshot_DiscardsItWhenThePageNavigatedToANonPublicAddress(t *testing.T) {
	s := newShots(t)
	s.browser.Capture = func(_ context.Context, shot clippings.Shot) error {
		visit(t, shot.Proxy, "http://169.254.169.254:8080/")
		visit(t, shot.Proxy, "http://169.254.169.254:8080/again")
		_, err := shot.Out.Write(testkit.PNG())
		return err
	}
	_, done, err := s.capture(t, "http://example.com/", false)
	s.wantFailed(t, done, err, "The page reached a non-public address: 169.254.169.254:8080")
	var refused *clippings.NonPublicError
	if !errors.As(err, &refused) || !errors.Is(err, netguard.ErrNotPublic) || len(refused.Hosts) != 1 {
		t.Errorf("err %#v", err)
	}
}

func TestScreenshotService_Capture_RefusesAnErrorPageWhenAskedTo(t *testing.T) {
	s := newShots(t)
	_, done, err := s.capture(t, "http://example.com/missing", true)
	s.wantFailed(t, done, err, "responds with code 404")
	if errors.Is(err, netguard.ErrNotPublic) {
		t.Errorf("counted as non-public: %v", err)
	}
	// Not asked to, the error page is the screenshot.
	_, done, err = s.capture(t, "http://example.com/missing", false)
	if err != nil {
		t.Fatal(err)
	}
	done()
}

func TestScreenshotService_Capture_TheSizeLimit_KeepsAScreenshotOfExactly50MiB(t *testing.T) {
	s := newShots(t)
	s.saveBytes(clippings.MaxScreenshotBytes)
	file, done, err := s.capture(t, "http://example.com/", false)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if info, err := s.app.Data.Stat(file); err != nil || info.Size() != 50<<20 {
		t.Errorf("file: %v, %v", info, err)
	}
}

func TestScreenshotService_Capture_TheSizeLimit_DeletesALongerOneAndFails(t *testing.T) {
	s := newShots(t)
	s.saveBytes(clippings.MaxScreenshotBytes + 1)
	_, done, err := s.capture(t, "http://example.com/", false)
	s.wantFailed(t, done, err, "The screenshot is 52428801 bytes, more than the 52428800 byte limit")
}

func TestScreenshotService_Capture_DeletesWhatAFailedCaptureLeftBehind(t *testing.T) {
	s := newShots(t)
	s.browser.Capture = func(_ context.Context, shot clippings.Shot) error {
		_, _ = io.WriteString(shot.Out, "half")
		return errors.New("timed out")
	}
	_, done, err := s.capture(t, "http://example.com/", false)
	s.wantFailed(t, done, err, "timed out")
}

func TestScreenshotService_Capture_CountsACaptureThatFailedAfterARefusalAsNonPublicNotAsAnError(t *testing.T) {
	s := newShots(t)
	s.internet.Set("localtest.me", "127.0.0.1")
	s.browser.Capture = func(_ context.Context, shot clippings.Shot) error {
		conn, err := net.Dial("tcp", shot.Proxy)
		if err != nil {
			return err
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "CONNECT localtest.me:443 HTTP/1.1\r\nHost: localtest.me:443\r\n\r\n")
		_, _ = io.ReadAll(conn)
		return errors.New("net::ERR_TUNNEL_CONNECTION_FAILED")
	}
	_, done, err := s.capture(t, "http://example.com/", false)
	s.wantFailed(t, done, err, "localtest.me:443")
	if !errors.Is(err, netguard.ErrNotPublic) {
		t.Errorf("err %v", err)
	}
}

func TestScreenshotService_Capture_PassesOnAFailureTheProxyHadNoPartIn(t *testing.T) {
	s := newShots(t)
	s.browser.Capture = func(context.Context, clippings.Shot) error { return errors.New("Chrome crashed") }
	_, done, err := s.capture(t, "http://example.com/", false)
	s.wantFailed(t, done, err, "Chrome crashed")
	if errors.Is(err, netguard.ErrNotPublic) {
		t.Errorf("err %v", err)
	}
}

// A URL the check refuses reaches neither the browser nor a proxy.
func TestScreenshotService_Capture_RefusesANonPublicURLBeforeTheBrowser(t *testing.T) {
	s := newShots(t)
	_, done, err := s.capture(t, "http://10.0.0.1/", false)
	s.wantFailed(t, done, err, "10.0.0.1")
	if !errors.Is(err, netguard.ErrNotPublic) || len(s.browser.Shots()) != 0 {
		t.Errorf("err %v, %d shots", err, len(s.browser.Shots()))
	}
}

// stored runs the command's storage for one clipping whose picture is
// picture, and returns the clipping and its media row.
func (s *shots) stored(t *testing.T, picture []byte) (store.WebClipping, store.Media) {
	t.Helper()
	s.saves(picture)
	memory := s.app.CreateMemory(t).ID
	// One the run does not reach, so the row's clipping is not just the first.
	trashed := s.app.CreateClipping(t, memory, "http://example.com/trashed", testkit.ClippingTrashed())
	c := s.app.CreateClipping(t, memory, "http://example.com/")
	res, err := s.run(t)
	if err != nil || res != (clippings.ShotResult{Total: 1, Captured: 1}) || trashed.ID == c.ID {
		t.Fatalf("run: %+v, %v", res, err)
	}
	id, _, ok, err := store.LiveScreenshot(context.Background(), s.app.Store.Read(), c.ID)
	if err != nil || !ok {
		t.Fatalf("no screenshot: %v", err)
	}
	m, _, err := store.MediaByID(context.Background(), s.app.Store.Read(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c, m
}

func (s *shots) run(t *testing.T) (clippings.ShotResult, error) {
	t.Helper()
	return s.app.Screenshotter().Run(context.Background(), 0, false, clippings.ShotProgress{
		Found: func(int) error { return nil },
		Item:  func(string, clippings.ShotOutcome, error) error { return nil },
	})
}

func TestMediaStorageService_StoreScreenshotForClipping_CreatesNoMediaRowWhenTheFileCannotBeWritten(t *testing.T) {
	s := newShots(t)
	// A file where the upload folder belongs.
	if err := s.app.Data.WriteFile("media/uploads", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := s.app.CreateClipping(t, s.app.CreateMemory(t).ID, "http://example.com/")
	if res, err := s.run(t); err != nil || res.Captured != 0 || res.Total != 1 {
		t.Fatalf("run: %+v, %v", res, err)
	}
	if _, _, ok, err := store.LiveScreenshot(context.Background(), s.app.Store.Read(), c.ID); ok || err != nil {
		t.Errorf("a media row was made: %v", err)
	}
	if !strings.Contains(s.app.Logs(), "Screenshot failed for WebClipping #") {
		t.Errorf("not logged:\n%s", s.app.Logs())
	}
}

func TestMediaStorageService_StoreScreenshotForClipping_StoresAScreenshotFileAndCreatesAMediaRecord(t *testing.T) {
	s := newShots(t)
	picture := bytes.Repeat([]byte("x"), 1024)
	_, m := s.stored(t, picture)
	if m.OriginalFilename != "screenshot.png" || m.MimeType != "image/png" || m.Type != store.MediaImage ||
		m.Size != 1024 || m.Order != 0 || m.ProcessingStatus != store.ProcessingComplete {
		t.Errorf("row %+v", m)
	}
	got, err := s.app.Data.ReadFile("media/" + m.Path)
	if err != nil || !bytes.Equal(got, picture) {
		t.Errorf("file: %d bytes, %v", len(got), err)
	}
	if info, err := s.app.Data.Stat("media/" + m.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("file mode: %v, %v", info, err)
	}
}

func TestMediaStorageService_StoreScreenshotForClipping_GeneratesAUUIDBasedFilenameForScreenshots(t *testing.T) {
	_, m := newShots(t).stored(t, []byte("fake-png"))
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(m.Filename) {
		t.Errorf("filename %q", m.Filename)
	}
}

func TestMediaStorageService_StoreScreenshotForClipping_StoresScreenshotsInTheUploadsYearMonthPath(t *testing.T) {
	s := newShots(t)
	_, m := s.stored(t, []byte("fake-png"))
	want := "uploads/" + s.app.Clock().Now().UTC().Format("2006/01") + "/" + m.Filename + ".png"
	if m.Path != want {
		t.Errorf("path %q, want %q", m.Path, want)
	}
}

func TestMediaStorageService_StoreScreenshotForClipping_AttachesTheScreenshotToTheCorrectClippingViaMorphRelationship(t *testing.T) {
	c, m := newShots(t).stored(t, []byte("fake-png"))
	if m.MediableType != store.MediableWebClipping || m.MediableID != c.ID {
		t.Errorf("row %+v, clipping %d", m, c.ID)
	}
}

// The check's record is filled in as far as it got.
func TestScreenshotter_CheckWithoutABrowser(t *testing.T) {
	s := newShots(t)
	s.browser.Program = ""
	r, err := s.app.Screenshotter().Check(context.Background())
	if !errors.Is(err, clippings.ErrChromiumNotFound) || r.OK || r.Path != "" || r.Message != err.Error() ||
		r.CheckedAt != s.app.Clock().Now().Unix() {
		t.Errorf("record %+v, %v", r, err)
	}
}

// TestScreenshotter_APictureOverTheLimitFromAPageWithARefusedPieceFails: the
// browser says so itself, and PHP, whose browser saves it, skips a clipping
// only for a refused page or frame.
func TestScreenshotter_APictureOverTheLimitFromAPageWithARefusedPieceFails(t *testing.T) {
	s := newShots(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.app.Browser = &clippings.Chrome{
		Configured: self, ExtraArgs: []string{"--klog-fake=refused-image"}, MaxPNG: 100,
		Exec: &proc.Exec{Heavy: func(context.Context) (func(), error) { return func() {}, nil }},
	}
	s.app.CreateClipping(t, s.app.CreateMemory(t).ID, "http://example.com/")
	var outcome clippings.ShotOutcome
	var failure error
	_, err = s.app.Screenshotter().Run(context.Background(), 0, false, clippings.ShotProgress{
		Found: func(int) error { return nil },
		Item: func(_ string, o clippings.ShotOutcome, err error) error {
			outcome, failure = o, err
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "The screenshot is 200 bytes, more than the 100 byte limit"
	if outcome != clippings.ShotFailed || failure == nil || failure.Error() != want {
		t.Errorf("outcome %d, %v", outcome, failure)
	}
	if !strings.Contains(s.app.Logs(), "Screenshot failed for WebClipping #") {
		t.Errorf("not logged:\n%s", s.app.Logs())
	}
}

func TestScreenshotter_CheckRefusesWhatIsNoPNG(t *testing.T) {
	s := newShots(t)
	s.saves([]byte("not a picture"))
	if r, err := s.app.Screenshotter().Check(context.Background()); err == nil || r.OK || !strings.Contains(r.Message, "not a PNG") {
		t.Errorf("record %+v, %v", r, err)
	}
}
