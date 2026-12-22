package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/config"
)

// holderEnv makes TestBrowserHolder the process that is killed: its value is
// the data folder and the proxy.
const holderEnv = "KLOG_TEST_BROWSER_HOLDER"

// heldURL is a page that never arrives: the browser asks its proxy, the
// test's own server, which does not answer.
const heldURL = "http://public.example/hold"

func holderConfig(t *testing.T, data string) *config.Config {
	t.Helper()
	cfg, err := config.Load([]string{
		"KLOG_URL=http://127.0.0.1", "KLOG_DATA_DIR=" + data, "KLOG_MAIL_TRANSPORT=log",
		"KLOG_SECRET=" + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)),
		"KLOG_CHROMIUM_PATH=" + os.Getenv("CHROMIUM_TEST_PATH"),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestBrowserHolder is not a test of its own: it is a klog that takes a
// screenshot until it is killed.
func TestBrowserHolder(t *testing.T) {
	data, proxy, ok := strings.Cut(os.Getenv(holderEnv), "\n")
	if !ok {
		t.Skip("run by TestBrowser_AKilledKlogsBrowserIsStoppedByTheNextSweep")
	}
	a, err := New(context.Background(), holderConfig(t, data), Options{Migrate: true, Tmp: true, SearchPath: os.Getenv("PATH")})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, a.Tmp, "chromium", "held")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "holder"), []byte(dir), 0o600); err != nil {
		t.Fatal(err)
	}
	err = a.Browser.Screenshot(context.Background(), clippings.Shot{URL: heldURL, Proxy: proxy, Dir: dir, Out: io.Discard})
	t.Fatalf("the holder was not killed: %v", err)
}

// naming are the running processes whose command line names dir.
func naming(dir string) []string {
	var found []string
	files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, []byte(dir+"/")) {
			found = append(found, strings.ReplaceAll(string(b), "\x00", " "))
		}
	}
	return found
}

// TestBrowser_AKilledKlogsBrowserIsStoppedByTheNextSweep: a real browser,
// found as the app finds it. Without one the test is skipped, except in CI.
func TestBrowser_AKilledKlogsBrowserIsStoppedByTheNextSweep(t *testing.T) {
	browser := &clippings.Chrome{Configured: os.Getenv("CHROMIUM_TEST_PATH"), SearchPath: os.Getenv("PATH")}
	if _, err := browser.Path(); err != nil {
		if ci := os.Getenv("CI"); ci != "" && ci != "0" {
			t.Fatalf("CI needs a browser: %v", err)
		}
		t.Skipf("no browser: %v", err)
	}
	held := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	proxy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.String() == heldURL {
			once.Do(func() { close(held) })
		}
		<-release
	}))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() { close(release) })

	data := testConfig(t).DataDir
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	holder := exec.Command(self, "-test.run=^TestBrowserHolder$", "-test.v")
	holder.Env = append(os.Environ(), holderEnv+"="+data+"\n"+proxy.Listener.Addr().String())
	var out bytes.Buffer
	holder.Stdout, holder.Stderr = &out, &out
	// A helper of the browser that outlives the holder holds its output.
	holder.WaitDelay = 5 * time.Second
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		_ = holder.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		_ = holder.Process.Kill()
		<-ended
	})
	select {
	case <-held:
	case <-ended:
		t.Fatalf("the holder ended:\n%s", &out)
	case <-time.After(time.Minute):
		t.Fatal("the holder never asked for the page")
	}
	b, err := os.ReadFile(filepath.Join(data, "holder"))
	if err != nil {
		t.Fatal(err)
	}
	dir := string(b)

	a := newTmpApp(t, holderConfig(t, data), false)
	// Beside a capture that is running, a sweep leaves it alone.
	if rep := a.SweepTmp(); len(rep.Removed) != 0 || rep.Killed != 0 || len(rep.Errors) != 0 {
		t.Errorf("the sweep beside a live capture: %+v", rep)
	}
	if len(naming(dir)) == 0 {
		t.Fatal("no browser is running")
	}

	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-ended
	rep := a.SweepTmp()
	if len(rep.Removed) != 1 || len(rep.Errors) != 0 {
		t.Errorf("the sweep after the kill: %+v", rep)
	}
	t.Logf("the sweep stopped %d processes", rep.Killed)
	// A process killed a moment ago may still be listed.
	left := naming(dir)
	for deadline := time.Now().Add(5 * time.Second); len(left) != 0 && time.Now().Before(deadline); left = naming(dir) {
		time.Sleep(50 * time.Millisecond)
	}
	if len(left) != 0 {
		t.Errorf("still running: %q", left)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the capture's folder: %v", err)
	}
}
