package clippings

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/proc"
)

// MaxScreenshotBytes is the largest screenshot kept
// (ScreenshotService::MAX_BYTES).
const MaxScreenshotBytes = 50 << 20

// ErrTooLarge is a screenshot, or a message from the browser, over its limit.
var ErrTooLarge = errors.New("the screenshot is over the size limit")

// Shot is one capture asked of a browser.
type Shot struct {
	URL string // ASCII, and already checked
	// Proxy is the host:port every request of the browser goes to, which
	// reaches public addresses only.
	Proxy string
	// Dir is the capture's own empty folder: the browser's home and profile.
	// The caller removes it.
	Dir string
	Out io.Writer // gets the PNG
	// Plain takes the window as it is, leaving overlays alone: the check
	// that the browser works (testPipeline).
	Plain bool
	// RefuseErrorPage fails a page that answers 400 to 599
	// (preventUnsuccessfulResponse).
	RefuseErrorPage bool
}

// Browser takes screenshots.
type Browser interface {
	// Path is the program that would run; ErrChromiumNotFound when there
	// is none.
	Path() (string, error)
	// Version is what the program calls itself; dir is its work folder.
	Version(ctx context.Context, dir string) (string, error)
	Screenshot(ctx context.Context, s Shot) error
}

// Chrome is Chromium or Google Chrome, run once per capture and driven over
// the DevTools pipe.
type Chrome struct {
	Configured string // KLOG_CHROMIUM_PATH, "" to search
	SearchPath string // where names are looked up; "" is proc.DefaultPath
	NoSandbox  bool
	Exec       *proc.Exec // its heavy gate is held for each capture
	ExtraArgs  []string   // switches added to every run
	MaxPNG     int        // 0 is MaxScreenshotBytes

	limits limits // zero values are the defaults; tests shorten them
}

type limits struct {
	process    time.Duration // the program's whole life
	capture    time.Duration // one capture, once the program runs
	call       time.Duration // one command (Puppeteer's protocolTimeout)
	navigation time.Duration // Puppeteer's navigation timeout
}

func (c *Chrome) timeouts() limits {
	l := c.limits
	for _, d := range []struct {
		to *time.Duration
		by time.Duration
	}{{&l.process, 75 * time.Second}, {&l.capture, 60 * time.Second}, {&l.call, 30 * time.Second}, {&l.navigation, 30 * time.Second}} {
		if *d.to == 0 {
			*d.to = d.by
		}
	}
	return l
}

func (c *Chrome) maxPNG() int {
	if c.MaxPNG > 0 {
		return c.MaxPNG
	}
	return MaxScreenshotBytes
}

// BrowserError is a capture the browser failed, with what it last wrote to
// stderr.
type BrowserError struct {
	Err    error
	Stderr []byte
}

func (e *BrowserError) Error() string {
	msg := e.Err.Error()
	if bytes.Contains(e.Stderr, []byte("No usable sandbox")) {
		msg += ". Chromium could not start its sandbox: install Google Chrome from Google's apt repository, or set KLOG_CHROMIUM_NO_SANDBOX=true"
	}
	return msg
}

func (e *BrowserError) Unwrap() error { return e.Err }

// Version runs the program with --version.
func (c *Chrome) Version(ctx context.Context, dir string) (string, error) {
	path, err := c.Path()
	if err != nil {
		return "", err
	}
	res, err := c.Exec.Run(ctx, proc.Cmd{
		Path: path, Args: []string{"--version"}, Dir: dir,
		Timeout: 10 * time.Second, MaxStdout: 4 << 10, MaxStderr: 4 << 10,
	})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("%s --version ended with status %d", path, res.ExitCode)
	}
	if err != nil {
		return "", &BrowserError{Err: err, Stderr: res.Stderr}
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

// accountsSink is where Google Chrome is told its account server is: a name
// that resolves nowhere, so its calls end at the proxy. No switch or feature
// stops it from making them.
const accountsSink = "klog.invalid"

// args are the program's switches. The proxy ones are what keeps the browser
// off private addresses: <-loopback> stops Chromium from sending loopback and
// link-local requests around the proxy, and WebRTC may not send UDP outside
// it. Full Chrome reads another switch for that than the headless shell does,
// so both are given. Refusing browser sign-in and the last disabled features
// stop Google Chrome from calling Google on its own (account list, Safe
// Browsing keys, search preconnect), as PHP's headless shell never does.
func (c *Chrome) args(s Shot) []string {
	args := []string{
		"--remote-debugging-pipe",
		"--headless",
		"--disable-gpu",
		"--user-data-dir=" + filepath.Join(s.Dir, "profile"),
		"--proxy-server=" + s.Proxy,
		"--proxy-bypass-list=<-loopback>",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--no-first-run",
		"--no-default-browser-check",
		"--password-store=basic",
		"--use-mock-keychain",
		"--disable-background-networking",
		"--disable-background-timer-throttling",
		"--disable-backgrounding-occluded-windows",
		"--disable-renderer-backgrounding",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--disable-dev-shm-usage",
		"--disable-component-update",
		"--disable-component-extensions-with-background-pages",
		"--disable-default-apps",
		"--disable-extensions",
		"--disable-sync",
		"--disable-domain-reliability",
		"--disable-client-side-phishing-detection",
		"--no-pings",
		"--metrics-recording-only",
		"--disable-search-engine-choice-screen",
		"--allow-browser-signin=false",
		"--gaia-url=https://" + accountsSink,
		"--disable-features=Translate,MediaRouter,OptimizationHints,NetworkTimeServiceQuerying,AimEnabled,PreconnectToSearch,SearchEnginePreconnector,SafeBrowsingHashPrefixRealTimeLookups,SafeBrowsingOhttpKeyService",
		"--disable-popup-blocking",
		"--enable-automation",
		"--hide-scrollbars",
		"--mute-audio",
		"--force-color-profile=srgb",
	}
	if c.NoSandbox {
		args = append(args, "--no-sandbox")
	}
	return append(append(args, c.ExtraArgs...), "about:blank")
}

// Screenshot starts the browser, takes s and stops it. Nothing of the
// browser is left when it returns, however it went.
func (c *Chrome) Screenshot(ctx context.Context, s Shot) (err error) {
	path, err := c.Path()
	if err != nil {
		return err
	}
	l := c.timeouts()
	p, err := c.Exec.StartPiped(ctx, proc.Cmd{
		Path: path, Args: c.args(s), Dir: s.Dir,
		Timeout: l.process, MaxStderr: 16 << 10, Heavy: true, ShortTemp: true,
	})
	if err != nil {
		return err
	}
	captureCtx, cancel := context.WithTimeout(ctx, l.capture)
	defer cancel()
	// The kill is what unblocks a write to a browser that stopped reading.
	stop := context.AfterFunc(captureCtx, p.Kill)
	defer stop()
	defer func() {
		p.Kill()
		// The group kill misses a helper that started its own session, and
		// this runs before Wait lets the next heavy program start.
		_, leftErr := proc.KillUsing(s.Dir, filepath.Base(path))
		res, _ := p.Wait()
		if err != nil {
			if ctxErr := captureCtx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
				err = fmt.Errorf("%w: %w", ctxErr, err)
			}
			err = &BrowserError{Err: errors.Join(err, leftErr), Stderr: res.Stderr}
		} else {
			err = leftErr
		}
	}()

	// Base64 of the largest PNG, and the rest of its message.
	maxMessage := (c.maxPNG()+2)/3*4 + 1<<20
	png, err := capturePage(captureCtx, newCDP(p.Out, p.In, maxMessage, l.call), s, l.navigation)
	if err != nil {
		return err
	}
	if len(png) > c.maxPNG() {
		return fmt.Errorf("%w: it is %d bytes, more than the %d byte limit", ErrTooLarge, len(png), c.maxPNG())
	}
	if _, err := s.Out.Write(png); err != nil {
		return fmt.Errorf("writing the screenshot: %w", err)
	}
	return nil
}
