package app

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/proc"
)

// TestBrowser_ACaptureWaitsForTheHeavyLock: the app's browser never runs
// beside a converter, whichever process holds the lock.
func TestBrowser_ACaptureWaitsForTheHeavyLock(t *testing.T) {
	a := newTmpApp(t, testConfig(t, "KLOG_CHROMIUM_PATH=/usr/bin/true"), false)
	release, err := a.heavyGate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	take := func(ctx context.Context) error {
		return a.Browser.Screenshot(ctx, clippings.Shot{URL: "http://example.com/", Dir: t.TempDir(), Out: io.Discard})
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := take(ctx); !errors.Is(err, proc.ErrHeavyWait) {
		t.Errorf("with the lock held: %v", err)
	}
	release()
	// The program is no browser, so it runs and the capture fails.
	if err := take(context.Background()); err == nil || errors.Is(err, proc.ErrHeavyWait) {
		t.Errorf("with the lock free: %v", err)
	}
}
