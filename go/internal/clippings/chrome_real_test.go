package clippings_test

// A real browser, pointed only at this machine: it reaches the pages of
// testkit's fake internet through the capture proxy, and nothing else.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/testkit"
)

// otherAddr is a second public address.
const otherAddr = "93.184.215.15"

// browserPath finds the browser the tests run. CI's runners have Google
// Chrome installed, and a missing one fails there. Elsewhere it is
// CHROMIUM_TEST_PATH, Playwright's headless shell or a Chromium on the
// machine, and without one the test is skipped. The user's own Google Chrome
// is never used.
func browserPath(t *testing.T) string {
	t.Helper()
	ci := os.Getenv("CI") != "" && os.Getenv("CI") != "0"
	if p := os.Getenv("CHROMIUM_TEST_PATH"); p != "" {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil && !ci && runtime.GOOS == "darwin" {
		shells, _ := filepath.Glob(filepath.Join(home, "Library/Caches/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-*/chrome-headless-shell"))
		if len(shells) > 0 {
			slices.Sort(shells)
			return shells[len(shells)-1]
		}
	}
	path, err := (&clippings.Chrome{SearchPath: os.Getenv("PATH")}).Path()
	if err != nil {
		if ci {
			t.Fatalf("CI needs a browser: %v", err)
		}
		t.Skipf("no browser: %v", err)
	}
	return path
}

// web is the sites a browser under test can reach, and the app whose network
// it reaches them over.
type web struct {
	app      *testkit.App
	internet *testkit.Internet
	chrome   *clippings.Chrome

	mu    sync.Mutex
	pages map[string]http.HandlerFunc // by host and path
}

func newWeb(t *testing.T) *web {
	t.Helper()
	w := &web{pages: map[string]http.HandlerFunc{}}
	path := browserPath(t)
	w.internet = testkit.NewInternet(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		h := w.pages[r.Host+r.URL.Path]
		w.mu.Unlock()
		if h == nil {
			http.NotFound(rw, r)
			return
		}
		h(rw, r)
	}))
	w.internet.Set("public.example", publicAddr)
	w.internet.Set("other.example", otherAddr)
	w.internet.Set("internal.example", "10.0.0.1")
	w.app = testkit.New(t, testkit.WithInternet(w.internet))
	w.chrome = &clippings.Chrome{Configured: path, Exec: &proc.Exec{Heavy: func(context.Context) (func(), error) {
		return func() {}, nil
	}}}
	return w
}

func (w *web) handle(url string, h http.HandlerFunc) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.pages[url] = h
}

func (w *web) page(url, body string, header ...string) {
	w.handle(url, func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		for i := 0; i+1 < len(header); i += 2 {
			rw.Header().Set(header[i], header[i+1])
		}
		_, _ = io.WriteString(rw, "<!doctype html><meta charset=utf-8>"+body)
	})
}

type result struct {
	picture  image.Image // nil when the capture failed
	refusals []clippings.Refusal
	err      error
}

// capture takes url through a proxy of its own, in shot.Dir or a new folder.
func (w *web) capture(t *testing.T, shot clippings.Shot) result {
	t.Helper()
	proxy, err := clippings.StartProxy(w.app.Net)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	var out bytes.Buffer
	shot.Proxy, shot.Out = proxy.URL(), &out
	if shot.Dir == "" {
		shot.Dir = t.TempDir()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	r := result{err: w.chrome.Screenshot(ctx, shot)}
	var failed *clippings.BrowserError
	if errors.As(r.err, &failed) {
		t.Logf("the browser's stderr: %s", failed.Stderr)
	}
	r.refusals = proxy.Refusals()
	if r.err == nil {
		r.picture, err = png.Decode(&out)
		if err != nil {
			t.Fatalf("the picture: %v", err)
		}
	} else if out.Len() != 0 {
		t.Errorf("a failed capture wrote %d bytes", out.Len())
	}
	if left := running(t, shot.Dir); len(left) != 0 {
		t.Errorf("still running after the capture: %q", left)
	}
	return r
}

// running are the command lines that name dir. A process killed a moment ago
// may still be listed, so it is asked again for a while.
func running(t *testing.T, dir string) []string {
	t.Helper()
	var found []string
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		found = commandLines(t, dir+"/")
		if len(found) == 0 || time.Now().After(deadline) {
			return found
		}
	}
}

func commandLines(t *testing.T, containing string) []string {
	t.Helper()
	var all []string
	if runtime.GOOS == "linux" {
		files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		for _, f := range files {
			if b, err := os.ReadFile(f); err == nil {
				all = append(all, strings.ReplaceAll(string(b), "\x00", " "))
			}
		}
	} else {
		b, err := exec.Command("ps", "-axww", "-o", "command=").Output()
		if err != nil {
			t.Fatal(err)
		}
		all = strings.Split(string(b), "\n")
	}
	return slices.DeleteFunc(all, func(line string) bool { return !strings.Contains(line, containing) })
}

// requested are the addresses a browser's network log names.
func requested(netLog string) []string {
	b, err := os.ReadFile(netLog)
	if err != nil {
		return []string{err.Error()}
	}
	urls := regexp.MustCompile(`"url":"[^"]*`).FindAllString(string(b), -1)
	slices.Sort(urls)
	return slices.Compact(urls)
}

var (
	red   = [3]uint32{0xffff, 0, 0}
	green = [3]uint32{0, 0xffff, 0}
	blue  = [3]uint32{0, 0, 0xffff}
	white = [3]uint32{0xffff, 0xffff, 0xffff}
)

func wantPixel(t *testing.T, img image.Image, x, y int, want [3]uint32) {
	t.Helper()
	r, g, b, _ := img.At(x, y).RGBA()
	if got := [3]uint32{r, g, b}; got != want {
		t.Errorf("pixel %d,%d is %04x, want %04x", x, y, got, want)
	}
}

// overlays is a tall page with a cookie banner, a fixed box over it that no
// selector names, and a block at its very end.
const overlays = `<style>
body{margin:0;background:#fff}
#tall{height:20000px;position:relative}
#end{position:absolute;left:0;bottom:0;width:100%;height:100px;background:#00f}
.cookie-banner{position:absolute;left:0;top:0;width:100%;height:200px;background:#f00}
#promo{position:fixed;left:0;top:300px;width:100%;height:400px;z-index:1000;background:#0f0}
</style><div id=tall><div id=end></div></div><div class=cookie-banner></div><div id=promo></div>`

func TestScreenshot_TakesTheWholePageWithoutItsOverlays(t *testing.T) {
	w := newWeb(t)
	w.page("public.example/", overlays)
	netLog := filepath.Join(t.TempDir(), "net.json")
	w.chrome.ExtraArgs = []string{"--log-net-log=" + netLog}
	r := w.capture(t, clippings.Shot{URL: "http://public.example/"})
	w.chrome.ExtraArgs = nil
	if r.err != nil {
		t.Fatal(r.err)
	}
	if size := r.picture.Bounds().Size(); size != image.Pt(1280, 20000) {
		t.Fatalf("the picture is %v", size)
	}
	wantPixel(t, r.picture, 640, 100, white)
	wantPixel(t, r.picture, 640, 500, white)
	wantPixel(t, r.picture, 640, 19950, blue)
	// The browser asked for nothing of its own: a refusal that is not the
	// page's would make a failure look like the page's doing.
	if len(r.refusals) != 0 {
		t.Errorf("refused %+v; the browser's requests: %q", r.refusals, requested(netLog))
	}

	// The check that the browser works takes the window as it is.
	r = w.capture(t, clippings.Shot{URL: "http://public.example/", Plain: true})
	if r.err != nil {
		t.Fatal(r.err)
	}
	if size := r.picture.Bounds().Size(); size != image.Pt(1280, 960) {
		t.Fatalf("the plain picture is %v", size)
	}
	wantPixel(t, r.picture, 640, 100, red)
	wantPixel(t, r.picture, 640, 500, green)

	// Plain http is not upgraded, which PHP's headless shell does not do.
	for _, a := range w.internet.Dialed() {
		if a != publicAddr+":80" {
			t.Errorf("connected to %s", a)
		}
	}
	// Every request carries PHP's user agent.
	for _, s := range w.internet.Requests() {
		if ua := s.Header.Get("User-Agent"); !strings.Contains(ua, "Chrome/131.0.0.0 Safari") {
			t.Errorf("%s %s was asked as %q", s.Host, s.URI, ua)
		}
	}
}

// TestScreenshot_StrictCSPBlocksInjection: a page whose policy refuses the
// style fails, as PHP's does; one that refuses only the script is captured
// with the style applied and the script not run.
func TestScreenshot_StrictCSPBlocksInjection(t *testing.T) {
	w := newWeb(t)
	w.page("public.example/style", "<p>text", "Content-Security-Policy", "style-src 'none'")
	r := w.capture(t, clippings.Shot{URL: "http://public.example/style"})
	if r.err == nil || !strings.Contains(r.err.Error(), "Could not load style") {
		t.Errorf("a strict style policy: %v", r.err)
	}
	w.page("public.example/script", overlays, "Content-Security-Policy", "script-src 'none'")
	r = w.capture(t, clippings.Shot{URL: "http://public.example/script"})
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantPixel(t, r.picture, 640, 100, white)
	wantPixel(t, r.picture, 640, 500, green)
}

func TestScreenshot_RefusesAnErrorPageWhenAskedTo(t *testing.T) {
	w := newWeb(t)
	w.handle("public.example/gone", func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(rw, "<p>gone")
	})
	w.handle("public.example/empty", func(rw http.ResponseWriter, _ *http.Request) {
		rw.WriteHeader(http.StatusInternalServerError)
	})
	for url, code := range map[string]string{
		"http://public.example/gone": "410", "http://public.example/empty": "500",
	} {
		r := w.capture(t, clippings.Shot{URL: url, RefuseErrorPage: true})
		if want := "The given url `" + url + "` responds with code " + code; r.err == nil || !strings.Contains(r.err.Error(), want) {
			t.Errorf("%s: %v", url, r.err)
		}
		if r := w.capture(t, clippings.Shot{URL: url}); r.err != nil {
			t.Errorf("%s, not refused: %v", url, r.err)
		}
	}
}

// TestScreenshot_NeverReachesAPrivateAddress: not by redirect, refresh,
// script, or anything a page loads. The server here listens on loopback, and
// must never be reached.
func TestScreenshot_NeverReachesAPrivateAddress(t *testing.T) {
	w := newWeb(t)
	var hits atomic.Int32
	private := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	private.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			hits.Add(1)
		}
	}
	private.Start()
	t.Cleanup(private.Close)
	host := private.Listener.Addr().String()

	redirect := func(to string) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, to, http.StatusFound) }
	}
	w.handle("public.example/redirect", redirect(private.URL+"/secret"))
	w.handle("public.example/https", redirect("https://"+host+"/secret"))
	w.handle("public.example/name", redirect("http://internal.example/secret"))
	w.page("public.example/refresh", `<meta http-equiv=refresh content="0;url=`+private.URL+`/secret">`)
	w.page("public.example/script", `<script>location.href = "`+private.URL+`/secret"</script>`)
	w.page("public.example/pieces", `<p>here
<img src="`+private.URL+`/pixel.png">
<iframe src="https://`+host+`/frame"></iframe>
<iframe src="http://internal.example/frame"></iframe>
<link rel=preconnect href="`+private.URL+`">
<link rel=prefetch href="`+private.URL+`/prefetch">
<script>
fetch("`+private.URL+`/fetched").catch(() => {});
new WebSocket("ws://`+host+`/ws");
new Worker(URL.createObjectURL(new Blob(['fetch("`+private.URL+`/worker").catch(() => {})'])));
navigator.sendBeacon("`+private.URL+`/beacon", "x");
window.open("`+private.URL+`/popup");
</script>`)

	for path, document := range map[string]string{
		"redirect": host, "https": "", "name": "internal.example", "refresh": host, "script": host, "pieces": "internal.example",
	} {
		t.Run(path, func(t *testing.T) {
			r := w.capture(t, clippings.Shot{URL: "http://public.example/" + path})
			var documents, all []string
			for _, f := range r.refusals {
				all = append(all, f.Host)
				if f.Document {
					documents = append(documents, f.Host)
				}
			}
			switch {
			case len(all) == 0:
				t.Errorf("nothing was refused (%v)", r.err)
			case document != "" && !slices.Contains(documents, document):
				t.Errorf("documents refused: %q of %q (%v)", documents, all, r.err)
			}
		})
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the private server was reached %d times", n)
	}
	for _, a := range w.internet.Dialed() {
		if !strings.HasPrefix(a, publicAddr+":") {
			t.Errorf("connected to %s", a)
		}
	}
}

func TestScreenshot_DownloadsNothing(t *testing.T) {
	w := newWeb(t)
	w.handle("public.example/file", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Disposition", `attachment; filename="klog-download.bin"`)
		rw.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(rw, "downloaded")
	})
	w.page("public.example/", `<a id=a href=/file download>x</a><script>document.getElementById("a").click()</script>`)
	dir := t.TempDir()
	if r := w.capture(t, clippings.Shot{URL: "http://public.example/", Dir: dir}); r.err != nil {
		t.Errorf("a page that downloads: %v", r.err)
	}
	if r := w.capture(t, clippings.Shot{URL: "http://public.example/file", Dir: dir}); r.err == nil {
		t.Error("a download was captured")
	}
	asked := 0
	for _, s := range w.internet.Requests() {
		if s.URI == "/file" {
			asked++
		}
	}
	if asked == 0 {
		t.Error("the file was never asked for")
	}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, err := os.ReadFile(path); err == nil && string(b) == "downloaded" && !strings.Contains(path, "Cache") {
				t.Errorf("a download at %s", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestScreenshot_WebRTCStaysInsideTheProxy: a page asking a STUN server over
// UDP gets no packet out. The control run, told to allow it, proves the
// listener would have heard.
func TestScreenshot_WebRTCStaysInsideTheProxy(t *testing.T) {
	w := newWeb(t)
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { udp.Close() })
	var packets atomic.Int32
	go func() {
		b := make([]byte, 2048)
		for {
			if _, _, err := udp.ReadFrom(b); err != nil {
				return
			}
			packets.Add(1)
		}
	}()
	w.page("public.example/", `<script>
const c = new RTCPeerConnection({iceServers: [{urls: "stun:`+udp.LocalAddr().String()+`"}]});
c.createDataChannel("x");
c.createOffer().then(o => c.setLocalDescription(o));
</script>`)
	shot := clippings.Shot{URL: "http://public.example/"}
	if r := w.capture(t, shot); r.err != nil {
		t.Fatal(r.err)
	}
	if n := packets.Load(); n != 0 {
		t.Errorf("%d UDP packets left the browser", n)
	}
	w.chrome.ExtraArgs = []string{"--force-webrtc-ip-handling-policy=default", "--webrtc-ip-handling-policy=default"}
	if r := w.capture(t, shot); r.err != nil {
		t.Fatal(r.err)
	}
	if packets.Load() == 0 {
		t.Error("the control run sent none either, so the first proves nothing")
	}
}

// TestScreenshot_WaitsForASlowFrameOfAnotherSite: a frame of another site
// runs in a process of its own, and the picture waits for what it loads.
// (A frame whose own server is slow to answer is not waited for, here as in
// Puppeteer: its blank first document already counts as idle.)
func TestScreenshot_WaitsForASlowFrameOfAnotherSite(t *testing.T) {
	w := newWeb(t)
	w.page("public.example/", `<body style="margin:0"><iframe src="http://other.example/frame" style="border:0;width:600px;height:400px"></iframe>`)
	// Three requests, since "almost idle" allows two.
	w.page("other.example/frame", `<body style="margin:0" onload="document.body.style.background='#f00'"><img src=/a><img src=/b><img src=/c>`)
	for _, image := range []string{"a", "b", "c"} {
		w.handle("other.example/"+image, func(rw http.ResponseWriter, _ *http.Request) {
			time.Sleep(4 * time.Second)
			http.Error(rw, "no picture", http.StatusNotFound)
		})
	}
	r := w.capture(t, clippings.Shot{URL: "http://public.example/"})
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantPixel(t, r.picture, 300, 200, red)
}

func TestScreenshot_FailuresLeaveNothingRunning(t *testing.T) {
	w := newWeb(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	w.handle("public.example/never", func(http.ResponseWriter, *http.Request) { <-release })
	w.page("public.example/dialog", `<script>alert("x")</script>`)
	clippings.SetNavigationTimeout(w.chrome, 3*time.Second)

	r := w.capture(t, clippings.Shot{URL: "http://public.example/never"})
	if !errors.Is(r.err, context.DeadlineExceeded) || !strings.Contains(r.err.Error(), "Navigation timeout of 3000 ms exceeded") {
		t.Errorf("a page that never answers: %v", r.err)
	}
	r = w.capture(t, clippings.Shot{URL: "http://public.example/dialog"})
	if r.err == nil || !strings.Contains(r.err.Error(), "dialog") {
		t.Errorf("a page with a dialog: %v", r.err)
	}
	w.chrome.MaxPNG = 100
	w.page("public.example/", overlays)
	r = w.capture(t, clippings.Shot{URL: "http://public.example/"})
	if !errors.Is(r.err, clippings.ErrTooLarge) {
		t.Errorf("a picture over the limit: %v", r.err)
	}
}

// TestScreenshot_WorksInADeepDataFolder: the capture's folder is the
// browser's home and temporary folder, where it makes sockets whose paths the
// system limits.
func TestScreenshot_WorksInADeepDataFolder(t *testing.T) {
	w := newWeb(t)
	w.page("public.example/", "<p>here")
	dir := t.TempDir()
	for len(dir) < 150 {
		dir = filepath.Join(dir, "a-folder-with-a-long-name")
	}
	dir = filepath.Join(dir, "tmp", "4194304", "chromium", "0123456789abcdef")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := w.capture(t, clippings.Shot{URL: "http://public.example/", Dir: dir}); r.err != nil {
		t.Fatal(r.err)
	}
}

// TestScreenshot_RenderersAreKilledFirstWhenMemoryRunsOut: Linux's OOM
// killer takes the highest score. Chromium gives a page's renderer 300, above
// a server's usual 0, whatever it inherits (CI's runner starts processes at
// 500).
func TestScreenshot_RenderersAreKilledFirstWhenMemoryRunsOut(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("oom_score_adj is Linux's")
	}
	w := newWeb(t)
	score := func(pid string) int {
		b, err := os.ReadFile("/proc/" + pid + "/oom_score_adj")
		if err != nil {
			return -10000
		}
		n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return n
	}
	var mu sync.Mutex
	var renderers []int
	dir := t.TempDir()
	w.page("public.example/", `<p>here<img src=/look>`)
	w.handle("public.example/look", func(http.ResponseWriter, *http.Request) {
		// A renderer's command line need not name the folder, so they
		// are found by their parents' group.
		browsers, _ := filepath.Glob("/proc/[0-9]*/cmdline")
		group := 0
		for _, f := range browsers {
			pid := filepath.Base(filepath.Dir(f))
			if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, []byte(dir+"/")) {
				n, _ := strconv.Atoi(pid)
				group, _ = syscall.Getpgid(n)
				break
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, f := range browsers {
			pid := filepath.Base(filepath.Dir(f))
			n, _ := strconv.Atoi(pid)
			b, err := os.ReadFile(f)
			if g, gerr := syscall.Getpgid(n); err == nil && gerr == nil && g == group && bytes.Contains(b, []byte("--type=renderer")) {
				renderers = append(renderers, score(pid))
			}
		}
	})
	if r := w.capture(t, clippings.Shot{URL: "http://public.example/", Dir: dir}); r.err != nil {
		t.Fatal(r.err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(renderers) == 0 {
		t.Fatal("no renderer was found")
	}
	for _, s := range renderers {
		if s < 300 {
			t.Errorf("a renderer's oom_score_adj is %d", s)
		}
	}
}

// TestScreenshot_AnOverlayButtonThatLeavesThePageFailsTheCapture: as PHP's
// does, so the next page or an error page is never the clipping's picture. A
// click that stays on the page does not. Each outcome is what PHP gave.
func TestScreenshot_AnOverlayButtonThatLeavesThePageFailsTheCapture(t *testing.T) {
	w := newWeb(t)
	button := func(js string) string { return `<button class=btn-accept onclick="` + js + `">Accept all</button>` }
	w.page("public.example/next", "<p>next")
	w.handle("public.example/slow", func(rw http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Second)
		_, _ = io.WriteString(rw, "<p>late")
	})
	w.handle("public.example/nothing", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusNoContent) })
	for name, c := range map[string]struct {
		page  string
		fails bool
	}{
		"reload":       {button("location.reload()"), true},
		"another-page": {button("location.href='/next'"), true},
		"form":         {`<form action=/next><button class=btn-accept>Accept all</button></form>`, true},
		"slow-page":    {button("location.href='/slow'"), true},
		"hash":         {button("location.hash='x'"), false},
		"history":      {button("history.pushState(null,'','/elsewhere')"), false},
		"no-content":   {button("location.href='/nothing'"), false},
		"javascript":   {`<a class=btn-accept href="javascript:void(0)">Accept all</a>`, false},
	} {
		t.Run(name, func(t *testing.T) {
			w.page("public.example/"+name, c.page)
			r := w.capture(t, clippings.Shot{URL: "http://public.example/" + name})
			if (r.err != nil) != c.fails {
				t.Errorf("error %v", r.err)
			}
		})
	}
}

// TestScreenshot_APDFIsNotCapturedAndAPasswordPageIs: what PHP's headless
// shell does, which full Chrome does otherwise of its own.
func TestScreenshot_APDFIsNotCapturedAndAPasswordPageIs(t *testing.T) {
	w := newWeb(t)
	w.handle("public.example/file.pdf", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/pdf")
		_, _ = io.WriteString(rw, onePagePDF())
	})
	w.handle("public.example/private", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		rw.Header().Set("Content-Type", "text/html")
		rw.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(rw, `<body style="margin:0;background:#f00">`)
	})
	r := w.capture(t, clippings.Shot{URL: "http://public.example/file.pdf"})
	if r.err == nil || !strings.Contains(r.err.Error(), "net::ERR_ABORTED") {
		t.Errorf("a PDF: %v", r.err)
	}
	r = w.capture(t, clippings.Shot{URL: "http://public.example/private"})
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantPixel(t, r.picture, 640, 500, red)
}

// onePagePDF is a small PDF that a viewer opens.
func onePagePDF() string {
	b := "%PDF-1.4\n"
	var offsets []int
	for i, o := range []string{
		"<</Type/Catalog/Pages 2 0 R>>", "<</Type/Pages/Kids[3 0 R]/Count 1>>",
		"<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 200]>>",
	} {
		offsets = append(offsets, len(b))
		b += fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	table := len(b)
	b += "xref\n0 4\n0000000000 65535 f \n"
	for _, o := range offsets {
		b += fmt.Sprintf("%010d 00000 n \n", o)
	}
	return b + fmt.Sprintf("trailer\n<</Size 4/Root 1 0 R>>\nstartxref\n%d\n%%%%EOF\n", table)
}

// TestScreenshot_APageThatGoesToTheBrowsersOwnSinkIsRefused: the name the
// browser's account calls go to is no way to have the refusal kept as a
// page's picture.
func TestScreenshot_APageThatGoesToTheBrowsersOwnSinkIsRefused(t *testing.T) {
	w := newWeb(t)
	w.page("public.example/", `<meta http-equiv=refresh content="0;url=http://klog.invalid/">`)
	r := w.capture(t, clippings.Shot{URL: "http://public.example/"})
	if !slices.ContainsFunc(r.refusals, func(f clippings.Refusal) bool { return f.Document && f.Host == "klog.invalid" }) {
		t.Errorf("refusals %+v (%v)", r.refusals, r.err)
	}
}

// tlsNet is a network of one https server with a certificate nobody trusts,
// which knows one name.
type tlsNet struct{ server string }

func (tlsNet) Resolve(_ context.Context, host string) ([]netip.Addr, error) {
	if host != "public.example" {
		return nil, errors.New("no such host")
	}
	return []netip.Addr{netip.MustParseAddr(publicAddr)}, nil
}

func (n tlsNet) DialAddrs(ctx context.Context, _ []netip.Addr, _ uint16) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, "tcp", n.server)
}

// TestScreenshot_ABadCertificateMakesNoCallOfTheBrowsersOwn: full Chrome
// would ask Google whether this network has a captive portal.
func TestScreenshot_ABadCertificateMakesNoCallOfTheBrowsersOwn(t *testing.T) {
	w := newWeb(t)
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy, err := clippings.StartProxy(tlsNet{server.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	err = w.chrome.Screenshot(context.Background(), clippings.Shot{
		URL: "https://public.example/", Proxy: proxy.URL(), Dir: t.TempDir(), Out: io.Discard,
	})
	if err == nil {
		t.Error("the certificate was taken")
	}
	// The browser may ask a moment after it shows its error.
	time.Sleep(time.Second)
	if r := proxy.Refusals(); len(r) != 0 {
		t.Errorf("refused %+v", r)
	}
}
