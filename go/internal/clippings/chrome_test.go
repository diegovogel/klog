package clippings

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/proc"
)

// The fake browser of these tests is the test binary itself, run again with
// Chrome's switches: it speaks the protocol on fd 3 and 4 and does what
// --klog-fake names.

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version":
			fmt.Println("Fake Chrome 1.2.3 ")
			os.Exit(0)
		case "--remote-debugging-pipe":
			fakeChrome()
			os.Exit(0)
		case "--klog-sleep":
			time.Sleep(time.Minute)
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

// sent is one command the fake got, as its log keeps it.
type sent struct {
	At        time.Time       `json:"at"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
}

type fake struct {
	scenario string
	out      *os.File
	log      *os.File
	// childWaits is set while the frame process has not been let run.
	childWaits bool
}

func (f *fake) write(v object) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	if _, err := f.out.Write(append(b, 0)); err != nil {
		os.Exit(0)
	}
}

func (f *fake) event(session, method string, params object) {
	f.write(object{"sessionId": session, "method": method, "params": params})
}

func (f *fake) idle(session, frame, loader string) {
	f.event(session, "Page.frameStartedLoading", object{"frameId": frame})
	f.event(session, "Page.lifecycleEvent", object{"frameId": frame, "loaderId": loader, "name": "init"})
	f.event(session, "Page.lifecycleEvent", object{"frameId": frame, "loaderId": loader, "name": "networkAlmostIdle"})
}

func fakeChrome() {
	f := &fake{out: os.NewFile(4, "out")}
	for _, a := range os.Args {
		if s, ok := strings.CutPrefix(a, "--klog-fake="); ok {
			f.scenario = s
		}
	}
	// The work folder is the capture's.
	if err := os.WriteFile("pid", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		panic(err)
	}
	log, err := os.Create("calls")
	if err != nil {
		panic(err)
	}
	f.log = log
	if f.scenario == "exit" {
		fmt.Fprintln(os.Stderr, "FATAL: No usable sandbox! and more")
		os.Exit(1)
	}
	in := bufio.NewReader(os.NewFile(3, "in"))
	for {
		b, err := in.ReadBytes(0)
		if err != nil {
			return
		}
		var c struct {
			ID int64 `json:"id"`
			sent
		}
		if err := json.Unmarshal(b[:len(b)-1], &c); err != nil {
			panic(err)
		}
		c.At = time.Now()
		if line, err := json.Marshal(c.sent); err == nil {
			fmt.Fprintf(f.log, "%s\n", line)
		}
		f.answer(c.ID, c.SessionID, c.Method)
	}
}

func (f *fake) answer(id int64, session, method string) {
	result := object{}
	switch method {
	case "Target.createTarget":
		result = object{"targetId": "T"}
	case "Target.attachToTarget":
		result = object{"sessionId": "S"}
	case "Page.getFrameTree":
		if f.scenario == "silent" {
			return
		}
		result = object{"frameTree": object{"frame": object{"id": "T", "loaderId": "L0"}}}
	case "Page.navigate":
		f.navigate()
		result = object{"frameId": "T", "loaderId": "L1"}
		switch f.scenario {
		case "refused":
			result["errorText"] = "net::ERR_EMPTY_RESPONSE"
		case "empty-404":
			result["errorText"] = "net::ERR_HTTP_RESPONSE_CODE_FAILURE"
		}
	case "Runtime.runIfWaitingForDebugger":
		if session == "F" && f.childWaits {
			f.childWaits = false
			f.idle("F", "frame", "LF")
		}
	case "Page.createIsolatedWorld":
		result = object{"executionContextId": 3}
	case "Runtime.callFunctionOn":
		result = object{"result": object{"type": "object", "subtype": "node", "objectId": "E"}}
		if f.scenario == "blocked-style" {
			result = object{"exceptionDetails": object{"text": "Uncaught", "exception": object{"description": "Error: Could not load style"}}}
		}
	case "DOM.describeNode":
		result = object{"node": object{"backendNodeId": 7}}
	case "DOM.resolveNode":
		if f.scenario == "left" {
			f.write(object{"id": id, "sessionId": session, "error": object{"code": -32000, "message": "Node with given id does not belong to the document"}})
			return
		}
	case "Page.captureScreenshot":
		if f.scenario == "refused-image" {
			fetchRefused()
			f.zeros(id, session, "200")
			return
		}
		switch f.scenario {
		case "hang-capture":
			return
		case "huge-message":
			f.event("S", "Page.lifecycleEvent", object{"name": strings.Repeat("x", 2<<20)})
		}
		if n, ok := strings.CutPrefix(f.scenario, "bytes-"); ok {
			f.zeros(id, session, n)
			return
		}
		result = object{"data": base64.StdEncoding.EncodeToString([]byte("the picture"))}
	}
	f.write(object{"id": id, "sessionId": session, "result": result})
}

// zeros replies with a picture of n zero bytes, written by hand: encoding it
// as JSON takes seconds under the race detector.
func (f *fake) zeros(id int64, session, n string) {
	size, err := strconv.Atoi(n)
	if err != nil {
		panic(err)
	}
	data := base64.StdEncoding.EncodeToString(make([]byte, size))
	if _, err := fmt.Fprintf(f.out, "{\"id\":%d,\"sessionId\":%q,\"result\":{\"data\":\"%s\"}}\x00", id, session, data); err != nil {
		os.Exit(0)
	}
}

func (f *fake) navigate() {
	status := 200
	if f.scenario == "404" || f.scenario == "empty-404" {
		status = 404
	}
	if code, ok := strings.CutPrefix(f.scenario, "status-"); ok {
		status, _ = strconv.Atoi(code)
	}
	request := object{"requestId": "L1", "loaderId": "L1", "frameId": "T", "type": "Document"}
	f.event("S", "Network.requestWillBeSent", request)
	// A frame's own document is not the page's status.
	f.event("S", "Network.requestWillBeSent", object{"requestId": "LX", "loaderId": "LX", "frameId": "other", "type": "Document"})
	f.event("S", "Network.responseReceived", object{"requestId": "L1", "loaderId": "L1", "frameId": "T", "type": "Document", "response": object{"status": status}})
	f.event("S", "Network.responseReceived", object{"requestId": "LX", "loaderId": "LX", "frameId": "other", "type": "Document", "response": object{"status": 500}})

	switch f.scenario {
	case "dialog":
		f.event("S", "Page.javascriptDialogOpening", object{"type": "alert"})
		return
	case "crash":
		f.event("S", "Inspector.targetCrashed", object{})
		return
	case "hang":
		return
	case "password":
		f.event("S", "Fetch.requestPaused", object{"requestId": "R1"})
		f.event("S", "Fetch.authRequired", object{"requestId": "R1"})
	case "deaf":
		f.goDeaf()
	case "frames":
		// A frame of another site: its process joins, waiting, and reports
		// on its own session.
		f.event("S", "Page.frameAttached", object{"frameId": "frame", "parentFrameId": "T"})
		f.event("S", "Page.frameStartedLoading", object{"frameId": "frame"})
		f.event("S", "Page.frameDetached", object{"frameId": "frame", "reason": "swap"})
		f.childWaits = true
		f.event("S", "Target.attachedToTarget", object{"sessionId": "F", "targetInfo": object{"type": "iframe"}, "waitingForDebugger": true})
		f.event("S", "Target.attachedToTarget", object{"sessionId": "W", "targetInfo": object{"type": "worker"}, "waitingForDebugger": true})
		f.event("F", "Inspector.targetCrashed", object{}) // only the frame's
	}
	f.idle("S", "T", "L1")
}

// goDeaf stops reading, with a helper in a session of its own that keeps the
// pipes open, and asks for so much that klog's commands fill the pipe.
func (f *fake) goDeaf() {
	self, err := os.Executable()
	if err != nil {
		panic(err)
	}
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	helper := exec.Command(self, "--klog-sleep", dir+"/helper")
	helper.ExtraFiles = []*os.File{os.NewFile(3, "in"), f.out}
	helper.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := helper.Start(); err != nil {
		panic(err)
	}
	if err := os.WriteFile("helper", []byte(strconv.Itoa(helper.Process.Pid)), 0o600); err != nil {
		panic(err)
	}
	for i := range 2000 {
		f.event("S", "Target.attachedToTarget", object{"sessionId": "F" + strconv.Itoa(i), "targetInfo": object{"type": "iframe"}})
	}
	time.Sleep(time.Minute)
}

// fetchRefused asks the proxy for a private picture, as a page's <img> would.
func fetchRefused() {
	for _, a := range os.Args {
		proxy, ok := strings.CutPrefix(a, "--proxy-server=")
		if !ok {
			continue
		}
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: proxy})}}
		res, err := client.Get("http://10.0.0.1/pixel.png")
		if err != nil || res.StatusCode != http.StatusForbidden {
			panic(fmt.Sprint("the picture was not refused: ", err))
		}
		_ = res.Body.Close()
	}
}

// fakeRun is one capture by the fake.
type fakeRun struct {
	chrome *Chrome
	dir    string
	out    bytes.Buffer
	shot   Shot
}

func newFakeRun(t *testing.T, scenario string) *fakeRun {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRun{dir: t.TempDir()}
	r.chrome = &Chrome{
		Configured: self,
		ExtraArgs:  []string{"--klog-fake=" + scenario},
		Exec: &proc.Exec{Heavy: func(context.Context) (func(), error) {
			return func() {}, nil
		}},
	}
	r.shot = Shot{URL: "http://example.com/", Proxy: "127.0.0.1:1", Dir: r.dir, Out: &r.out}
	return r
}

func (r *fakeRun) take() error { return r.chrome.Screenshot(context.Background(), r.shot) }

// calls is what the fake was sent.
func (r *fakeRun) calls(t *testing.T) []sent {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var out []sent
	for line := range bytes.Lines(b) {
		var s sent
		if err := json.Unmarshal(line, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func methods(calls []sent) []string {
	var out []string
	for _, c := range calls {
		out = append(out, strings.TrimPrefix(c.SessionID+" "+c.Method, " "))
	}
	return out
}

func find(t *testing.T, calls []sent, method string) sent {
	t.Helper()
	i := slices.IndexFunc(calls, func(c sent) bool { return c.Method == method })
	if i < 0 {
		t.Fatalf("%s was not sent: %q", method, methods(calls))
	}
	return calls[i]
}

// stopped fails the test if the fake still runs.
func (r *fakeRun) stopped(t *testing.T) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the browser %d still runs (%v)", pid, err)
	}
}

func TestChrome_CaptureSendsTheCommandsInOrder(t *testing.T) {
	r := newFakeRun(t, "ok")
	if err := r.take(); err != nil {
		t.Fatal(err)
	}
	r.stopped(t)
	if r.out.String() != "the picture" {
		t.Errorf("wrote %q", r.out.String())
	}
	calls := r.calls(t)
	want := []string{
		"Browser.setDownloadBehavior", "Target.createTarget", "Target.attachToTarget",
		"S Page.getFrameTree", "S Target.setAutoAttach", "S Page.enable", "S Page.setLifecycleEventsEnabled",
		"S Inspector.enable", "S Emulation.setUserAgentOverride", "S Emulation.setDeviceMetricsOverride",
		"S Emulation.setTouchEmulationEnabled", "S Network.enable", "S Fetch.enable", "S Page.navigate",
		"S Page.createIsolatedWorld",
		// Each element is handed to the page's world, as Puppeteer does.
		"S Runtime.callFunctionOn", "S DOM.describeNode", "S DOM.resolveNode", "S Runtime.releaseObject",
		"S Runtime.callFunctionOn", "S DOM.describeNode", "S DOM.resolveNode", "S Runtime.releaseObject",
		"S Page.captureScreenshot",
	}
	if got := methods(calls); !slices.Equal(got, want) {
		t.Errorf("sent\n%q\nwant\n%q", got, want)
	}
	for method, params := range map[string]string{
		"Browser.setDownloadBehavior":        `{"behavior":"deny"}`,
		"Emulation.setUserAgentOverride":     `{"userAgent":"` + userAgent + `"}`,
		"Emulation.setDeviceMetricsOverride": `{"deviceScaleFactor":1,"height":960,"mobile":false,"screenOrientation":{"angle":0,"type":"portraitPrimary"},"width":1280}`,
		"Page.navigate":                      `{"url":"http://example.com/"}`,
		"Page.captureScreenshot":             `{"captureBeyondViewport":true,"format":"png","fromSurface":true}`,
		"Target.setAutoAttach":               `{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":true}`,
		"Page.setLifecycleEventsEnabled":     `{"enabled":true}`,
		"Emulation.setTouchEmulationEnabled": `{"enabled":false}`,
		"Fetch.enable":                       `{"handleAuthRequests":true,"patterns":[{"resourceType":"Document"}]}`,
		"DOM.describeNode":                   `{"objectId":"E"}`,
		"DOM.resolveNode":                    `{"backendNodeId":7}`,
		"Runtime.releaseObject":              `{"objectId":"E"}`,
	} {
		if got := string(find(t, calls, method).Params); got != params {
			t.Errorf("%s got %s, want %s", method, got, params)
		}
	}
	var style, script struct {
		Arguments []struct{ Value string }
	}
	added := slices.DeleteFunc(slices.Clone(calls), func(c sent) bool { return c.Method != "Runtime.callFunctionOn" })
	for i, into := range []any{&style, &script} {
		if err := json.Unmarshal(added[i].Params, into); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range added {
		if params := string(c.Params); !strings.Contains(params, `"userGesture":true`) || !strings.Contains(params, `"returnByValue":false`) {
			t.Errorf("callFunctionOn got %s", params)
		}
	}
	// What no switch gives.
	want2 := `{"plugins":{"always_open_pdf_externally":true},"alternate_error_pages":{"enabled":false}}`
	if b, err := os.ReadFile(filepath.Join(r.dir, "profile/Default/Preferences")); err != nil || string(b) != want2 {
		t.Errorf("preferences %q, %v", b, err)
	}
	if style.Arguments[0].Value != overlayCSS || script.Arguments[0].Value != overlayScript {
		t.Error("the page did not get the overlay style, then the script")
	}
	// The page gets a second before the picture.
	if d := find(t, calls, "Page.captureScreenshot").At.Sub(added[1].At); d < overlayDelay {
		t.Errorf("captured %s after the script", d)
	}
}

func TestChrome_PlainCaptureLeavesThePageAlone(t *testing.T) {
	r := newFakeRun(t, "ok")
	r.shot.Plain = true
	if err := r.take(); err != nil {
		t.Fatal(err)
	}
	calls := r.calls(t)
	if got := methods(calls); slices.Contains(got, "S Page.createIsolatedWorld") || slices.Contains(got, "S Runtime.callFunctionOn") {
		t.Errorf("sent %q", got)
	}
	if got := string(find(t, calls, "Page.captureScreenshot").Params); !strings.Contains(got, `"captureBeyondViewport":false`) {
		t.Errorf("captureScreenshot got %s", got)
	}
}

// TestChrome_WaitsForAFrameInItsOwnProcess: the frame's session is set up and
// let run, and the picture waits for it.
func TestChrome_WaitsForAFrameInItsOwnProcess(t *testing.T) {
	r := newFakeRun(t, "frames")
	r.shot.Plain = true
	if err := r.take(); err != nil {
		t.Fatal(err)
	}
	got := methods(r.calls(t))
	for _, want := range []string{
		"F Target.setAutoAttach", "F Page.enable", "F Page.setLifecycleEventsEnabled", "F Inspector.enable",
		"F Emulation.setUserAgentOverride", "F Runtime.runIfWaitingForDebugger", "W Runtime.runIfWaitingForDebugger",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("%q was not sent: %q", want, got)
		}
	}
	if slices.Index(got, "F Runtime.runIfWaitingForDebugger") < slices.Index(got, "F Page.setLifecycleEventsEnabled") {
		t.Errorf("the frame ran before it was set up: %q", got)
	}
	if slices.Contains(got, "W Page.enable") {
		t.Errorf("a worker was set up as a page: %q", got)
	}
}

func TestChrome_FailedCaptures(t *testing.T) {
	for _, c := range []struct {
		scenario string
		set      func(*fakeRun)
		want     string
		is       error
	}{
		{scenario: "dialog", want: "the page opened a dialog", is: errDialog},
		{scenario: "crash", want: "the page crashed", is: errCrashed},
		{scenario: "hang", set: func(r *fakeRun) { r.chrome.limits.navigation = 300 * time.Millisecond },
			want: "Navigation timeout of 300 ms exceeded", is: context.DeadlineExceeded},
		{scenario: "silent", set: func(r *fakeRun) { r.chrome.limits.call = 300 * time.Millisecond },
			want: "Page.getFrameTree: context deadline exceeded", is: context.DeadlineExceeded},
		{scenario: "hang-capture", set: func(r *fakeRun) { r.chrome.limits.capture = 2 * time.Second },
			want: "deadline exceeded", is: context.DeadlineExceeded},
		{scenario: "exit", want: "set KLOG_CHROMIUM_NO_SANDBOX=true", is: errBrowserGone},
		{scenario: "refused", want: "net::ERR_EMPTY_RESPONSE at http://example.com/"},
		{scenario: "blocked-style", want: "Could not load style"},
		{scenario: "404", set: func(r *fakeRun) { r.shot.RefuseErrorPage = true },
			want: "The given url `http://example.com/` responds with code 404"},
		{scenario: "empty-404", set: func(r *fakeRun) { r.shot.RefuseErrorPage = true },
			want: "responds with code 404"},
		{scenario: "ok", set: func(r *fakeRun) { r.chrome.MaxPNG = len("the picture") - 1 },
			want: "The screenshot is 11 bytes, more than the 10 byte limit", is: ErrTooLarge},
		{scenario: "left", want: "DOM.resolveNode: Node with given id does not belong to the document"},
		{scenario: "huge-message", set: func(r *fakeRun) { r.chrome.MaxPNG = 64 },
			want: "a message from the browser is over", is: ErrTooLarge},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			r := newFakeRun(t, c.scenario)
			if c.set != nil {
				c.set(r)
			}
			start := time.Now()
			err := r.take()
			// Well inside the capture's own minute.
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("took %s", took)
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q in it", err, c.want)
			}
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("error %v is not %v", err, c.is)
			}
			var browser *BrowserError
			if !errors.As(err, &browser) {
				t.Errorf("error %T carries no stderr", err)
			}
			if r.out.Len() != 0 {
				t.Errorf("wrote %q", r.out.String())
			}
			r.stopped(t)
		})
	}
}

// TestChrome_AnErrorPageIsCapturedUnlessRefused: an error status is only a
// failure when the caller says so.
func TestChrome_AnErrorPageIsCapturedUnlessRefused(t *testing.T) {
	for _, scenario := range []string{"404", "empty-404"} {
		r := newFakeRun(t, scenario)
		r.shot.Plain = true
		if err := r.take(); err != nil || r.out.Len() == 0 {
			t.Errorf("%s: %v, %d bytes", scenario, err, r.out.Len())
		}
	}
	r := newFakeRun(t, "ok")
	r.shot.Plain, r.shot.RefuseErrorPage = true, true
	if err := r.take(); err != nil {
		t.Errorf("a 200 page: %v", err)
	}
}

func TestChrome_CanceledCaptureIsStopped(t *testing.T) {
	r := newFakeRun(t, "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := r.chrome.Screenshot(ctx, r.shot)
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "Navigation timeout") {
		t.Errorf("error %v", err)
	}
	r.stopped(t)
}

func TestChrome_Version(t *testing.T) {
	r := newFakeRun(t, "ok")
	v, err := r.chrome.Version(context.Background(), r.dir)
	if err != nil || v != "Fake Chrome 1.2.3" {
		t.Errorf("version %q, %v", v, err)
	}
}

// TestScreenshotService_SendsEveryBrowserRequestThroughTheProxyLoopbackIncluded:
// the switches PHP gives Chromium, and the window, identity and wait it asks
// for.
func TestScreenshotService_SendsEveryBrowserRequestThroughTheProxyLoopbackIncluded(t *testing.T) {
	var g struct {
		Data struct {
			CSS, Script   string
			Width, Height int
			DelayMs       int    `json:"delay_ms"`
			UserAgent     string `json:"user_agent"`
			WaitUntil     string `json:"wait_until"`
			FullPage      bool   `json:"full_page"`
			Args          []string
		}
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "screenshot_overlay.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	d := g.Data
	args := (&Chrome{}).args(Shot{Proxy: "127.0.0.1:1", Dir: "/work"})
	if len(d.Args) != 3 {
		t.Fatalf("PHP gives %q", d.Args)
	}
	for _, a := range append(d.Args, "--webrtc-ip-handling-policy=disable_non_proxied_udp", "--user-data-dir=/work/profile") {
		if !slices.Contains(args, a) {
			t.Errorf("no %s in %q", a, args)
		}
	}
	if slices.Contains(args, "--no-sandbox") {
		t.Error("the sandbox is off without being asked")
	}
	if args := (&Chrome{NoSandbox: true}).args(Shot{}); !slices.Contains(args, "--no-sandbox") || args[len(args)-1] != "about:blank" {
		t.Errorf("args %q", args)
	}
	if d.CSS != overlayCSS || d.Script != overlayScript {
		t.Error("the overlay style and script are not PHP's")
	}
	if d.Width != viewportWidth || d.Height != viewportHeight || d.UserAgent != userAgent ||
		time.Duration(d.DelayMs)*time.Millisecond != overlayDelay || d.WaitUntil != "networkidle2" || !d.FullPage {
		t.Errorf("PHP captures with %+v", d)
	}
}

func TestChrome_Path(t *testing.T) {
	preferred, others := preferredPaths, otherPaths
	t.Cleanup(func() { preferredPaths, otherPaths = preferred, others })
	program := func(dir, name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	search, outside := t.TempDir(), t.TempDir()
	preferredPaths, otherPaths = nil, nil
	want := func(c *Chrome, path string) {
		t.Helper()
		got, err := c.Path()
		if path == "" {
			if !errors.Is(err, ErrChromiumNotFound) {
				t.Errorf("found %q, %v, want none", got, err)
			}
		} else if got != path || err != nil {
			t.Errorf("found %q, %v, want %s", got, err, path)
		}
	}
	auto := &Chrome{SearchPath: search}
	want(auto, "")
	last := program(outside, "installed", 0o755)
	otherPaths = map[string][]string{runtime.GOOS: {last}}
	want(auto, last)
	named := program(search, "google-chrome", 0o755)
	want(auto, named)
	first := program(search, "chromium", 0o755)
	want(auto, first)
	best := program(outside, "chrome", 0o755)
	preferredPaths = map[string][]string{runtime.GOOS: {best}}
	want(auto, best)

	// A configured program has no fallback.
	want(&Chrome{Configured: named, SearchPath: search}, named)
	want(&Chrome{Configured: filepath.Join(search, "absent"), SearchPath: search}, "")
	want(&Chrome{Configured: program(outside, "not-executable", 0o644), SearchPath: search}, "")
}

// TestScreenshot_OversizedPNGFails: D39's limit is 50 MiB, and a picture may
// be that long, to the byte. A smaller limit stands in for it here.
func TestScreenshot_OversizedPNGFails(t *testing.T) {
	if n := (&Chrome{}).maxPNG(); n != 50<<20 {
		t.Errorf("the limit is %d", n)
	}
	const limit = 1 << 20
	for _, size := range []int{limit, limit + 1} {
		r := newFakeRun(t, "bytes-"+strconv.Itoa(size))
		r.chrome.MaxPNG, r.shot.Plain = limit, true
		err := r.take()
		if size <= limit {
			if err != nil || r.out.Len() != size {
				t.Errorf("%d bytes: %v, wrote %d", size, err, r.out.Len())
			}
		} else if !errors.Is(err, ErrTooLarge) || r.out.Len() != 0 {
			t.Errorf("%d bytes: %v, wrote %d", size, err, r.out.Len())
		}
	}
}

// TestChrome_APasswordPageIsNotAFailure: the request goes on, and a question
// for a password is turned down, so the page shows.
func TestChrome_APasswordPageIsNotAFailure(t *testing.T) {
	r := newFakeRun(t, "password")
	r.shot.Plain = true
	if err := r.take(); err != nil {
		t.Fatal(err)
	}
	calls := r.calls(t)
	for method, params := range map[string]string{
		"Fetch.continueRequest":  `{"requestId":"R1"}`,
		"Fetch.continueWithAuth": `{"authChallengeResponse":{"response":"CancelAuth"},"requestId":"R1"}`,
	} {
		if got := string(find(t, calls, method).Params); got != params {
			t.Errorf("%s got %s, want %s", method, got, params)
		}
	}
}

// TestChrome_TheErrorPageRange: 400 to 599.
func TestChrome_TheErrorPageRange(t *testing.T) {
	for status, refused := range map[string]bool{"399": false, "400": true, "599": true, "600": false} {
		r := newFakeRun(t, "status-"+status)
		r.shot.Plain, r.shot.RefuseErrorPage = true, true
		if err := r.take(); (err != nil) != refused {
			t.Errorf("%s: %v", status, err)
		}
	}
}

// TestChrome_ABrowserThatStopsReadingIsStillStopped: a helper that left the
// group keeps the pipes open, so only closing our end frees the write. On
// Linux the helper is then found by the folder it names and stopped.
func TestChrome_ABrowserThatStopsReadingIsStillStopped(t *testing.T) {
	r := newFakeRun(t, "deaf")
	r.chrome.limits.capture = 2 * time.Second
	helper := func() int {
		b, err := os.ReadFile(filepath.Join(r.dir, "helper"))
		if err != nil {
			return 0
		}
		pid, _ := strconv.Atoi(string(b))
		return pid
	}
	t.Cleanup(func() {
		if pid := helper(); pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	done := make(chan error, 1)
	go func() { done <- r.take() }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the capture never returned")
	}
	r.stopped(t)
	if runtime.GOOS != "linux" {
		return
	}
	pid := helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil || len(b) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the helper %d still runs", pid)
		}
	}
}

// TestChrome_APictureSurvivesAHelperThatCouldNotBeStopped: it is logged, and
// the next sweep has it.
func TestChrome_APictureSurvivesAHelperThatCouldNotBeStopped(t *testing.T) {
	r := newFakeRun(t, "ok")
	var logs bytes.Buffer
	r.chrome.Log = slog.New(slog.NewTextHandler(&logs, nil))
	r.chrome.leftovers = func(string, ...string) (int, error) { return 1, errors.New("process 7 did not end") }
	if err := r.take(); err != nil || r.out.String() != "the picture" {
		t.Errorf("%v, %q", err, r.out.String())
	}
	if !strings.Contains(logs.String(), "process 7 did not end") {
		t.Errorf("logs %q", logs.String())
	}
}

// TestCDP_AFloodOfMessagesEndsTheConnection: what nobody takes is bounded.
func TestCDP_AFloodOfMessagesEndsTheConnection(t *testing.T) {
	out, in := io.Pipe()
	c := newCDP(out, io.Discard, 1<<10, time.Second)
	c.maxQueued = 4 << 10
	message := append([]byte(`{"method":"Page.loadEventFired","params":{}}`), 0)
	// The reader stops at the limit, so the writes are not waited for.
	t.Cleanup(func() { _ = out.Close() })
	go func() {
		for range 200 {
			if _, err := in.Write(message); err != nil {
				return
			}
		}
		_ = in.Close()
	}()
	// Nothing is taken until the reader is done.
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		c.mu.Lock()
		err := c.err
		c.mu.Unlock()
		if err != nil {
			break
		}
	}
	if _, err := c.next(context.Background()); !errors.Is(err, ErrTooLarge) {
		t.Errorf("error %v", err)
	}
}
