package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// klog clippings screenshot (ScreenshotClippings.php) and klog screenshots
// check (VerifyScreenshotPipeline.php). testkit's browser fetches the page
// through the capture proxy, from the fake internet; PHP's tests stand a
// mock in for the screenshot service.

type shotApp struct {
	*testkit.App
	browser  *testkit.Browser
	internet *testkit.Internet
	memory   int64
}

func newShotApp(t *testing.T) *shotApp {
	t.Helper()
	internet := testkit.NewInternet(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<title>Page</title><body><p>Page</p></body>")
	}))
	internet.Set("example.com", publicAddr)
	browser := testkit.NewBrowser()
	a := testkit.New(t, testkit.WithInternet(internet), testkit.WithBrowser(browser))
	return &shotApp{App: a, browser: browser, internet: internet, memory: a.CreateMemory(t).ID}
}

func (a *shotApp) clipping(t *testing.T, path string) store.WebClipping {
	t.Helper()
	return a.CreateClipping(t, a.memory, "http://example.com/"+path)
}

// withScreenshot gives the clipping a screenshot with a file.
func (a *shotApp) withScreenshot(t *testing.T, clippingID int64) store.Media {
	t.Helper()
	return a.CreateMedia(t, store.MediableWebClipping, clippingID, testkit.MediaFile([]byte("old-screenshot")))
}

// shoot runs the command on a's app, as `klog clippings screenshot` with args
// does.
func (a *shotApp) shoot(t *testing.T, args ...string) string {
	t.Helper()
	limit, force, err := parseScreenshotFlags(args)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	var out bytes.Buffer
	if err := screenshotClippings(context.Background(), a.App.App, IO{In: strings.NewReader(""), Out: &out}, limit, force); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

// screenshotRows are the ids of the live media of clippings, in order.
func screenshotRows(t *testing.T, a *testkit.App) []int64 {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(),
		`SELECT id FROM media WHERE mediable_type = 'web_clipping' AND deleted_at IS NULL ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

// filesUnder lists the files of a folder of the data folder, relative to it.
func filesUnder(t *testing.T, a *testkit.App, dir string) []string {
	t.Helper()
	var files []string
	root := filepath.Join(a.Config.DataDir, dir)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			files = append(files, rel)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// wantNoCaptureLeftovers fails when a capture left its folder behind.
func wantNoCaptureLeftovers(t *testing.T, a *testkit.App) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(a.Config.DataDir, a.Tmp, "chromium"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("capture folders left: %v", entries)
	}
}

func errorLogs(a *testkit.App) int { return strings.Count(a.Logs(), `"level":"ERROR"`) }

func attempts(t *testing.T, a *testkit.App, id int64) int64 {
	t.Helper()
	return clippingRow(t, a, id).ScreenshotAttempts
}

func TestScreenshotClippings_ClippingsScreenshot_CountsAnOversizedScreenshotAsAFailedAttemptAndStoresNothing(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(_ context.Context, s clippings.Shot) error {
		return s.Out.(*os.File).Truncate(clippings.MaxScreenshotBytes + 1)
	}
	c := a.clipping(t, "big")
	wantLines(t, a.shoot(t), "Captured 0/1 screenshots. 1 failed.")
	if n := errorLogs(a.App); n != 1 || !strings.Contains(a.Logs(), "byte limit") {
		t.Errorf("%d errors logged:\n%s", n, a.Logs())
	}
	if rows, files := screenshotRows(t, a.App), filesUnder(t, a.App, "media"); len(rows) != 0 || len(files) != 0 {
		t.Errorf("rows %v, files %v", rows, files)
	}
	if n := attempts(t, a.App, c.ID); n != 1 {
		t.Errorf("attempts %d", n)
	}
	wantNoCaptureLeftovers(t, a.App)
}

func TestScreenshotClippings_ClippingsScreenshot_FailsWhenBrowsershotIsNotInstalled(t *testing.T) {
	a := newShotApp(t)
	a.browser.Program = ""
	c := a.clipping(t, "1")
	var out bytes.Buffer
	stdio := IO{Out: &out, Err: io.Discard}
	code := exitCode(stdio, "clippings", screenshotClippings(context.Background(), a.App.App, stdio, 10, false))
	want := "Chromium was not found. Install Google Chrome or set KLOG_CHROMIUM_PATH, then run: klog screenshots check\n"
	if code != 1 || out.String() != want {
		t.Errorf("exit %d, output %q", code, out.String())
	}
	if n := attempts(t, a.App, c.ID); n != 0 {
		t.Errorf("attempts %d", n)
	}
}

func TestScreenshotClippings_ClippingsScreenshot_ReportsWhenAllClippingsAlreadyHaveScreenshots(t *testing.T) {
	a := newShotApp(t)
	a.withScreenshot(t, a.clipping(t, "1").ID)
	if out := a.shoot(t); out != "All web clippings already have screenshots.\n" {
		t.Errorf("output %q", out)
	}
	if shots := a.browser.Shots(); len(shots) != 0 {
		t.Errorf("shots %v", shots)
	}
}

func TestScreenshotClippings_ClippingsScreenshot_SkipsAClippingOnAPrivateAddressWithoutStartingABrowserOrLoggingAnError(t *testing.T) {
	for name, url := range map[string]string{
		"cloud metadata": "http://169.254.169.254/latest/meta-data/",
		"loopback":       "http://127.0.0.1:8080/",
		"not http":       "file:///etc/passwd",
	} {
		t.Run(name, func(t *testing.T) {
			a := newShotApp(t)
			c := a.CreateClipping(t, a.memory, url)
			wantLines(t, a.shoot(t), "  Skipped, not a public address: "+url)
			if shots := a.browser.Shots(); len(shots) != 0 {
				t.Errorf("shots %v", shots)
			}
			if dialed := a.internet.Dialed(); len(dialed) != 0 {
				t.Errorf("dialed %v", dialed)
			}
			wantNoErrorLog(t, a.App)
			if rows := screenshotRows(t, a.App); len(rows) != 0 || attempts(t, a.App, c.ID) != 1 {
				t.Errorf("rows %v", rows)
			}
		})
	}
}

func TestScreenshotClippings_ClippingsScreenshot_CapturesScreenshotsForClippingsWithoutOne(t *testing.T) {
	a := newShotApp(t)
	a.clipping(t, "1")
	a.clipping(t, "2")
	out := a.shoot(t, "--limit=0")
	want := "Found 2 web clipping(s) to screenshot.\n  Captured: http://example.com/1\n  Captured: http://example.com/2\nCaptured 2/2 screenshots. 0 failed.\n"
	if out != want {
		t.Errorf("output %q", out)
	}
	if rows, files := screenshotRows(t, a.App), filesUnder(t, a.App, "media"); len(rows) != 2 || len(files) != 2 {
		t.Errorf("rows %v, files %v", rows, files)
	}
	if r := a.internet.Requests(); len(r) != 2 || r[0].URI != "/1" || r[1].URI != "/2" {
		t.Errorf("sent %v", r)
	}
	wantNoCaptureLeftovers(t, a.App)
}

func TestScreenshotClippings_ClippingsScreenshot_SkipsClippingsThatAlreadyHaveAScreenshot(t *testing.T) {
	a := newShotApp(t)
	old := a.withScreenshot(t, a.clipping(t, "done").ID)
	a.clipping(t, "new")
	wantLines(t, a.shoot(t, "--limit=0"), "Found 1 web clipping(s) to screenshot.")
	if rows := screenshotRows(t, a.App); len(rows) != 2 || rows[0] != old.ID {
		t.Errorf("rows %v", rows)
	}
	if shots := a.browser.Shots(); len(shots) != 1 || shots[0].URL != "http://example.com/new" {
		t.Errorf("shots %v", shots)
	}
}

func TestScreenshotClippings_ClippingsScreenshot_HandlesCaptureFailuresGracefullyAndContinues(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(_ context.Context, s clippings.Shot) error {
		if strings.HasSuffix(s.URL, "/1") {
			return errors.New("Connection timed out")
		}
		_, err := s.Out.Write(testkit.PNG())
		return err
	}
	bad := a.clipping(t, "1")
	a.clipping(t, "2")
	out := a.shoot(t, "--limit=0")
	wantLines(t, out, "Found 2 web clipping(s) to screenshot.", "  Failed: http://example.com/1 \u2014 Connection timed out",
		"Captured 1/2 screenshots. 1 failed.", "1 clipping(s) still need screenshots.")
	if rows := screenshotRows(t, a.App); len(rows) != 1 {
		t.Errorf("rows %v", rows)
	}
	for _, want := range []string{"Screenshot failed for WebClipping #" + strconv.FormatInt(bad.ID, 10),
		`"url":"http://example.com/1"`, `"error":"Connection timed out"`} {
		if !strings.Contains(a.Logs(), want) {
			t.Errorf("log lacks %s:\n%s", want, a.Logs())
		}
	}
	wantNoCaptureLeftovers(t, a.App)
}

func TestScreenshotClippings_ClippingsScreenshot_RespectsTheLimitOption(t *testing.T) {
	a := newShotApp(t)
	for _, p := range []string{"1", "2", "3"} {
		a.clipping(t, p)
	}
	wantLines(t, a.shoot(t, "--limit=1"), "Found 1 web clipping(s) to screenshot.", "2 clipping(s) still need screenshots.")
	if rows := screenshotRows(t, a.App); len(rows) != 1 {
		t.Errorf("rows %v", rows)
	}
}

func TestScreenshotClippings_ClippingsScreenshot_IncrementsScreenshotAttemptsOnEachTry(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(context.Context, clippings.Shot) error { return errors.New("Failed") }
	c := a.clipping(t, "1")
	a.shoot(t)
	if n := attempts(t, a.App, c.ID); n != 1 {
		t.Errorf("attempts %d", n)
	}
	a.shoot(t)
	if n := attempts(t, a.App, c.ID); n != 2 {
		t.Errorf("attempts %d after a second run", n)
	}
}

func TestScreenshotClippings_ClippingsScreenshot_SkipsClippingsThatHaveReachedMaxScreenshotAttempts(t *testing.T) {
	a := newShotApp(t)
	c := a.clipping(t, "1")
	execOn(t, a.App, "UPDATE web_clippings SET screenshot_attempts = 14 WHERE id = ?", c.ID)
	if out := a.shoot(t); out != "All web clippings already have screenshots.\n" {
		t.Errorf("output %q", out)
	}
}

// Two runs at once would each give the clipping a screenshot.
func TestScreenshotClippings_RunsTakeTurns(t *testing.T) {
	for _, args := range [][]string{nil, {"--force"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			a := newShotApp(t)
			clipping := a.clipping(t, "page")
			if args != nil {
				a.withScreenshot(t, clipping.ID)
			}
			started, release := make(chan struct{}, 2), make(chan struct{})
			a.browser.Capture = func(_ context.Context, shot clippings.Shot) error {
				started <- struct{}{}
				<-release
				_, err := shot.Out.Write(testkit.PNG())
				return err
			}
			first := make(chan string, 1)
			go func() { first <- a.shoot(t, args...) }()
			<-started

			limit, force, err := parseScreenshotFlags(args)
			if err != nil {
				t.Fatal(err)
			}
			out, w := io.Pipe()
			second := make(chan error, 1)
			go func() {
				err := screenshotClippings(context.Background(), a.App.App, IO{In: strings.NewReader(""), Out: w}, limit, force)
				_ = w.CloseWithError(err)
				second <- err
			}()
			lines := bufio.NewReader(out)
			if line, err := lines.ReadString('\n'); err != nil || line != "Waiting for another screenshot run to finish.\n" {
				t.Errorf("the second run began with %q (%v)", line, err)
			}
			close(release)
			wantLines(t, <-first, "Captured 1/1 screenshots. 0 failed.")
			rest, err := io.ReadAll(lines)
			if err := errors.Join(err, <-second); err != nil {
				t.Fatal(err)
			}
			want := "All web clippings already have screenshots."
			if force {
				want = "Captured 1/1 screenshots. 0 failed."
			}
			wantLines(t, string(rest), want)

			if rows := screenshotRows(t, a.App); len(rows) != 1 {
				t.Errorf("live screenshots %v", rows)
			}
			if files := filesUnder(t, a.App, "media"); len(files) != 1 {
				t.Errorf("files %v", files)
			}
		})
	}
}

func TestScreenshotClippings_ClippingsScreenshot_RecapturesAllClippingsWhenForceIsUsed(t *testing.T) {
	a := newShotApp(t)
	old := a.withScreenshot(t, a.clipping(t, "with").ID)
	a.clipping(t, "without")
	wantLines(t, a.shoot(t, "--force", "--limit=0"), "Found 2 web clipping(s) to screenshot.", "Captured 2/2 screenshots. 0 failed.")
	rows := screenshotRows(t, a.App)
	if len(rows) != 2 || slices.Contains(rows, old.ID) {
		t.Errorf("rows %v, old %d", rows, old.ID)
	}
	if files := filesUnder(t, a.App, "media"); len(files) != 2 || slices.Contains(files, filepath.FromSlash(old.Path)) {
		t.Errorf("files %v, old %s", files, old.Path)
	}
	// An error page may be a first screenshot, but never replaces one.
	refuses := map[string]bool{}
	for _, s := range a.browser.Shots() {
		refuses[s.URL] = s.RefuseErrorPage
	}
	if len(refuses) != 2 || !refuses["http://example.com/with"] || refuses["http://example.com/without"] {
		t.Errorf("error pages refused: %v", refuses)
	}
}

// wantOldScreenshotOnly checks that the clipping has the screenshot it had,
// row and file, and nothing else.
func wantOldScreenshotOnly(t *testing.T, a *shotApp, old store.Media) {
	t.Helper()
	if rows := screenshotRows(t, a.App); !slices.Equal(rows, []int64{old.ID}) {
		t.Errorf("rows %v, want %d", rows, old.ID)
	}
	if files := filesUnder(t, a.App, "media"); !slices.Equal(files, []string{filepath.FromSlash(old.Path)}) {
		t.Errorf("files %v, want %s", files, old.Path)
	}
	wantNoCaptureLeftovers(t, a.App)
}

func TestScreenshotClippings_ClippingsScreenshot_KeepsTheOldScreenshotWhenAForcedCaptureFails(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(context.Context, clippings.Shot) error { return errors.New("Chrome crashed") }
	old := a.withScreenshot(t, a.clipping(t, "1").ID)
	wantLines(t, a.shoot(t, "--force"), "Captured 0/1 screenshots. 1 failed.")
	wantOldScreenshotOnly(t, a, old)
}

func TestScreenshotClippings_ClippingsScreenshot_KeepsTheOldScreenshotWhenStoringAForcedCaptureFails(t *testing.T) {
	a := newShotApp(t)
	old := a.withScreenshot(t, a.clipping(t, "1").ID)
	execOn(t, a.App, `CREATE TRIGGER full BEFORE INSERT ON media BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	wantLines(t, a.shoot(t, "--force"), "Captured 0/1 screenshots. 1 failed.")
	if !strings.Contains(a.Logs(), "disk full") {
		t.Errorf("not logged:\n%s", a.Logs())
	}
	wantOldScreenshotOnly(t, a, old)
}

func TestScreenshotClippings_ClippingsScreenshot_KeepsOnlyTheOldScreenshotWhenItsRowCannotBeDeleted(t *testing.T) {
	a := newShotApp(t)
	old := a.withScreenshot(t, a.clipping(t, "1").ID)
	execOn(t, a.App, `CREATE TRIGGER stuck BEFORE UPDATE ON media BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`)
	wantLines(t, a.shoot(t, "--force"), "Captured 0/1 screenshots. 1 failed.")
	wantOldScreenshotOnly(t, a, old)
}

func TestScreenshotClippings_ClippingsScreenshot_IncludesClippingsAtMaxAttemptsWhenForceIsUsed(t *testing.T) {
	a := newShotApp(t)
	c := a.clipping(t, "1")
	execOn(t, a.App, "UPDATE web_clippings SET screenshot_attempts = 14 WHERE id = ?", c.ID)
	wantLines(t, a.shoot(t, "--force"), "Found 1 web clipping(s) to screenshot.", "Captured 1/1 screenshots. 0 failed.")
}

// A run that is stopped is not a failed capture: nothing is logged for it and
// the next clipping is not tried.
func TestScreenshotClippings_Interrupted(t *testing.T) {
	a := newShotApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.browser.Capture = func(context.Context, clippings.Shot) error {
		cancel()
		return ctx.Err()
	}
	a.clipping(t, "1")
	second := a.clipping(t, "2")
	var out bytes.Buffer
	err := screenshotClippings(ctx, a.App.App, IO{Out: &out}, 0, false)
	if !errors.Is(err, context.Canceled) || strings.Contains(out.String(), "Failed") {
		t.Errorf("err %v, output %q", err, out.String())
	}
	wantNoErrorLog(t, a.App)
	if n := attempts(t, a.App, second.ID); n != 0 {
		t.Errorf("the run went on: %d attempts", n)
	}
	wantNoCaptureLeftovers(t, a.App)
}

// A check cut off by a signal says nothing about the browser.
func TestScreenshotsCheck_Interrupted(t *testing.T) {
	a := newShotApp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.browser.Capture = func(context.Context, clippings.Shot) error {
		cancel()
		return ctx.Err()
	}
	var out bytes.Buffer
	if err := screenshotsCheck(ctx, a.App.App, IO{Out: &out, Err: io.Discard}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if r, ok, err := a.Screenshots().LastCheck(context.Background()); ok || err != nil {
		t.Errorf("recorded %+v, %v", r, err)
	}
	if out.Len() != 0 {
		t.Errorf("reported %q", out.String())
	}
}

// check runs `klog screenshots check` on a's app.
func (a *shotApp) check(t *testing.T) (code int, out string) {
	t.Helper()
	var o bytes.Buffer
	stdio := IO{Out: &o, Err: io.Discard}
	code = exitCode(stdio, "screenshots", screenshotsCheck(context.Background(), a.App.App, stdio))
	return code, o.String()
}

func lastCheck(t *testing.T, a *testkit.App) clippings.CheckRecord {
	t.Helper()
	r, ok, err := a.Screenshots().LastCheck(context.Background())
	if err != nil || !ok {
		t.Fatalf("last check: %v (found %v)", err, ok)
	}
	return r
}

func TestVerifyScreenshotPipeline_ClippingsVerifyPipeline_SucceedsWhenThePipelineReturnsTrue(t *testing.T) {
	a := newShotApp(t)
	code, out := a.check(t)
	want := "Chromium: /usr/bin/chromium\nVersion: Chromium 1.2.3\nSandbox: on\nPipeline OK.\n"
	if code != 0 || out != want {
		t.Errorf("exit %d, output %q", code, out)
	}
	if r := lastCheck(t, a.App); !r.OK || r.Version != "Chromium 1.2.3" || r.Message != "" {
		t.Errorf("record %+v", r)
	}
	// The check needs no network.
	if shots := a.browser.Shots(); len(shots) != 1 || !shots[0].Plain || !strings.HasPrefix(shots[0].URL, "data:") {
		t.Errorf("shots %v", shots)
	}
	wantNoCaptureLeftovers(t, a.App)
}

func TestVerifyScreenshotPipeline_ClippingsVerifyPipeline_ReportsAClearErrorWhenThePipelineReturnsFalse(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(context.Context, clippings.Shot) error { return nil }
	code, out := a.check(t)
	if code != 1 || !strings.Contains(out, "Chromium saved no output") || strings.Contains(out, "Pipeline OK.") {
		t.Errorf("exit %d, output %q", code, out)
	}
	if r := lastCheck(t, a.App); r.OK || !strings.Contains(r.Message, "saved no output") {
		t.Errorf("record %+v", r)
	}
}

func TestVerifyScreenshotPipeline_ClippingsVerifyPipeline_SurfacesTheUnderlyingExceptionMessageWhenTestPipelineThrows(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(context.Context, clippings.Shot) error {
		return &clippings.BrowserError{
			Err:    errors.New("Could not find Chromium executable at /opt/chromium/chrome"),
			Stderr: []byte("last words\n"),
		}
	}
	code, out := a.check(t)
	want := "Sandbox: on\nCould not find Chromium executable at /opt/chromium/chrome\nlast words\n"
	if code != 1 || !strings.HasSuffix(out, want) {
		t.Errorf("exit %d, output %q", code, out)
	}
}

// wrapped is an error whose own words leave out what it wraps.
type wrapped struct{ cause error }

func (w wrapped) Error() string { return "cause-outer" }
func (w wrapped) Unwrap() error { return w.cause }

func TestVerifyScreenshotPipeline_ClippingsVerifyPipeline_AlsoSurfacesAPreviousExceptionMessageWhenPresent(t *testing.T) {
	a := newShotApp(t)
	a.browser.Capture = func(context.Context, clippings.Shot) error { return wrapped{errors.New("cause-deep")} }
	code, out := a.check(t)
	if code != 1 || !strings.Contains(out, "cause-outer\ncause-deep\n") {
		t.Errorf("exit %d, output %q", code, out)
	}
}

// A check by hand that passes leaves the settings page nothing of an earlier
// failure to show. One that fails, or one beside a queued check, leaves it.
func TestScreenshotsCheck_ForgetsTheSettingsPagesOldFailure(t *testing.T) {
	broken := func(context.Context, clippings.Shot) error { return nil }
	for name, c := range map[string]struct {
		capture func(context.Context, clippings.Shot) error
		queued  bool
		want    string
	}{
		"passed":                   {want: clippings.StateIdle},
		"failed":                   {capture: broken, want: clippings.StateFailed},
		"passed, one still queued": {queued: true, want: clippings.StateQueued},
	} {
		t.Run(name, func(t *testing.T) {
			a := newShotApp(t)
			a.browser.Capture = c.capture
			f, ctx := a.Screenshots(), context.Background()
			state := clippings.StateFailed
			if c.queued {
				state = clippings.StateQueued
			}
			if err := a.Store.Write(ctx, func(tx *store.Tx) error {
				if c.queued {
					if err := f.QueueCheck(tx.Context(), tx, false); err != nil {
						return err
					}
				}
				return f.Mark(tx.Context(), tx, state, "from the settings page")
			}); err != nil {
				t.Fatal(err)
			}
			a.check(t)
			if got, err := f.Status(ctx); err != nil || got.State != c.want {
				t.Errorf("status %q, %v, want %q", got.State, err, c.want)
			}
		})
	}
}

// The commands through Main, each with its own app and the real browser code.
// The "browser" is a program that only fails, so nothing is started that
// could reach a network.
func TestCLI_ScreenshotCommands(t *testing.T) {
	env, _ := testEnv(t, "KLOG_CHROMIUM_PATH=/usr/bin/false")
	cfg, err := config.Load(env, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := app.New(context.Background(), cfg, app.Options{Migrate: true, LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.CloseRunning(); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := run(t, env, "clippings", "screenshot", "--force", "--limit=0")
	if code != 0 || out != "All web clippings already have screenshots.\n" || errOut != "" {
		t.Errorf("screenshot: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, out, errOut = run(t, env, "screenshots", "check")
	if code != 1 || !strings.HasPrefix(out, "Chromium: /usr/bin/false\nSandbox: on\n") || errOut != "" {
		t.Errorf("check: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if left, err := filepath.Glob(filepath.Join(cfg.DataDir, "tmp", "*")); err != nil || len(left) != 0 {
		t.Errorf("work folders left: %v, %v", left, err)
	}
	for _, args := range [][]string{{"screenshots"}, {"screenshots", "install"}, {"screenshots", "check", "now"}, {"clippings", "screenshot", "now"}} {
		if code, _, errOut := run(t, env, args...); code != 2 || !strings.Contains(errOut, "screenshots check") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}

// A removal that a media backup defers is done before a command that runs the
// browser ends, as before `klog memories delete` does.
func TestScreenshotCommands_WaitForAMediaBackup(t *testing.T) {
	env, dir := testEnv(t)
	file := filepath.Join(dir, "media", "old.png")
	held := make(chan struct{})
	cfg, err := config.Load(env, "")
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := app.New(context.Background(), cfg, app.Options{Migrate: true, LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := migrated.CloseRunning(); err != nil {
		t.Fatal(err)
	}
	e := &environment{io: IO{Out: io.Discard, Err: io.Discard, Env: env}}
	err = e.withWorkFolder(context.Background(), func(a *app.App) error {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			return err
		}
		release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, false)
		if err != nil || !ok {
			return errors.New("the backup's lock is taken")
		}
		go func() {
			time.Sleep(200 * time.Millisecond)
			release()
			close(held)
		}()
		return a.Removals.Remove(a.Data, "media/old.png")
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-held:
	default:
		t.Error("the command ended while the backup held the lock")
		<-held
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file: %v", err)
	}
}

func TestScreenshotClippings_ClippingsScreenshot_KeepsNoScreenshotOfAClippingDeletedForGoodDuringTheCapture(t *testing.T) {
	for _, c := range []struct {
		name  string
		force bool
	}{{"first capture", false}, {"recapture", true}} {
		t.Run(c.name, func(t *testing.T) {
			a := newShotApp(t)
			clip := a.clipping(t, "1")
			if c.force {
				a.withScreenshot(t, clip.ID)
			}
			a.browser.Capture = func(ctx context.Context, s clippings.Shot) error {
				if _, err := memories.ForceDelete(ctx, memories.Deps{DB: a.Store, Data: a.Data, Now: a.Clock().Now, Logger: a.App.App.Logger, Removals: a.App.App.Removals}, a.memory); err != nil {
					return err
				}
				_, err := s.Out.Write(testkit.PNG())
				return err
			}
			var args []string
			if c.force {
				args = []string{"--force"}
			}
			wantLines(t, a.shoot(t, args...), "  Skipped, deleted during the capture: http://example.com/1",
				"Captured 0/1 screenshots. 1 failed.")
			var rows int
			if err := a.Store.Read().QueryRowContext(context.Background(), "SELECT count(*) FROM media").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if files := filesUnder(t, a.App, "media"); rows != 0 || len(files) != 0 {
				t.Errorf("%d media rows, files %v", rows, files)
			}
			wantNoErrorLog(t, a.App)
			wantNoCaptureLeftovers(t, a.App)
		})
	}
}
