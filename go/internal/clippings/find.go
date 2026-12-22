package clippings

import (
	"errors"
	"fmt"
	"runtime"

	"github.com/diegovogel/klog/internal/proc"
)

// ErrChromiumNotFound is no browser to take screenshots with.
var ErrChromiumNotFound = errors.New("no Chromium or Google Chrome found (set KLOG_CHROMIUM_PATH)")

// browserNames are looked up in the search path, in this order.
var browserNames = []string{
	"chrome-headless-shell", "headless_shell", "chromium", "chromium-browser",
	"google-chrome-stable", "google-chrome",
}

// Where browsers are installed outside the search path. Google Chrome's own
// package is taken first: unlike a wrapper script or a snap, it is the
// program itself, and Ubuntu's AppArmor profile lets it use its sandbox. On
// macOS the user's own Google Chrome is never picked up.
var (
	preferredPaths = map[string][]string{"linux": {"/opt/google/chrome/chrome"}}
	otherPaths     = map[string][]string{
		"linux":  {"/snap/bin/chromium"},
		"darwin": {"/Applications/Chromium.app/Contents/MacOS/Chromium"},
	}
)

// Path is the browser to run: the configured one, which has no fallback, or
// else the first found.
func (c *Chrome) Path() (string, error) {
	if c.Configured != "" {
		path, err := proc.Resolve(c.Configured, "")
		if err != nil {
			return "", fmt.Errorf("%w: KLOG_CHROMIUM_PATH %s is not a program", ErrChromiumNotFound, c.Configured)
		}
		return path, nil
	}
	search := c.SearchPath
	if search == "" {
		search = proc.DefaultPath
	}
	for _, p := range preferredPaths[runtime.GOOS] {
		if path, err := proc.Resolve(p, ""); err == nil {
			return path, nil
		}
	}
	for _, name := range browserNames {
		if path, err := proc.Resolve(name, search); err == nil {
			return path, nil
		}
	}
	for _, p := range otherPaths[runtime.GOOS] {
		if path, err := proc.Resolve(p, ""); err == nil {
			return path, nil
		}
	}
	return "", ErrChromiumNotFound
}
