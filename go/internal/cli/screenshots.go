package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/store"
)

// chromiumMissing stands for PHP's "Browsershot is not installed".
const chromiumMissing = "Chromium was not found. Install Google Chrome or set KLOG_CHROMIUM_PATH, then run: klog screenshots check"

// withWorkFolder is withApp for a command that runs the browser: the app has
// a work folder for it, which is removed, and finds programs on this
// process's PATH.
func (e *environment) withWorkFolder(ctx context.Context, fn func(a *app.App) error) error {
	cfg, err := e.config()
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{Tmp: true, LogOut: e.io.Err, SearchPath: envValue(e.io.Env, "PATH")})
	if err != nil {
		return err
	}
	return guarded(ctx, a, e.name, a.CloseCommand, func() error {
		err := fn(a)
		// A removal a media backup deferred waits for it here.
		if drainErr := a.Removals.Drain(ctx); err == nil {
			err = drainErr
		}
		return err
	})
}

// screenshotClippings is `klog clippings screenshot`, printing what
// ScreenshotClippings prints. A failed capture does not fail the command, and
// like PHP's it runs whether or not the admin switched screenshots off.
func screenshotClippings(ctx context.Context, a *app.App, stdio IO, limit int64, force bool) error {
	// The browser is looked for first, as PHP looks for Browsershot.
	if _, err := a.Browser.Path(); err != nil {
		return printed(chromiumMissing)
	}
	say, warn := console(stdio)
	res, err := a.Screenshotter().Run(ctx, limit, force, clippings.ShotProgress{
		Waiting: func() error { return say("<info>Waiting for another screenshot run to finish.</info>") },
		Found: func(n int) error {
			if n == 0 {
				return say("<info>All web clippings already have screenshots.</info>")
			}
			return say("<info>Found %d web clipping(s) to screenshot.</info>", n)
		},
		Item: func(url string, o clippings.ShotOutcome, err error) error {
			switch o {
			case clippings.Captured:
				return say("  Captured: %s", url)
			case clippings.SkippedNotPublic:
				return warn("  Skipped, not a public address: %s", url)
			case clippings.SkippedDeleted:
				return warn("  Skipped, deleted during the capture: %s", url)
			}
			return warn("  Failed: %s \u2014 %s", url, consoleLiteral(err.Error()))
		},
	})
	if err != nil || res.Total == 0 {
		return err
	}
	if err := say("<info>Captured %d/%d screenshots. %d failed.</info>", res.Captured, res.Total, res.Total-res.Captured); err != nil {
		return err
	}
	if res.Remaining > 0 {
		return say("<info>%d clipping(s) still need screenshots.</info>", res.Remaining)
	}
	return nil
}

// runScreenshots is `klog screenshots check`, in place of
// clippings:verify-pipeline.
func runScreenshots(ctx context.Context, env *environment, args []string) error {
	if len(args) != 1 || args[0] != "check" {
		return errUsage
	}
	return env.withWorkFolder(ctx, func(a *app.App) error {
		return screenshotsCheck(ctx, a, env.io)
	})
}

// screenshotsCheck takes a picture of a small page and says how it went. The
// result is kept: the daily run starts only after a check that passed. One
// that passed also forgets what the settings page still says of the last check
// it queued, unless that one is still to run or running.
func screenshotsCheck(ctx context.Context, a *app.App, stdio IO) error {
	record, checkErr := a.Screenshotter().Check(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if record.Path != "" {
		fmt.Fprintf(stdio.Out, "Chromium: %s\n", record.Path)
	}
	if record.Version != "" {
		fmt.Fprintf(stdio.Out, "Version: %s\n", record.Version)
	}
	sandbox := "on"
	if a.Config.Media.ChromiumNoSandbox {
		sandbox = "off"
	}
	fmt.Fprintf(stdio.Out, "Sandbox: %s\n", sandbox)

	f := a.Screenshots()
	if err := a.Store.Write(ctx, func(tx *store.Tx) error {
		if err := f.SaveCheck(tx.Context(), tx, record); err != nil || checkErr != nil {
			return err
		}
		open, err := store.JobOpen(tx.Context(), tx, clippings.CheckJobKind)
		if err != nil || open {
			return err
		}
		return f.Clear(tx.Context(), tx)
	}); err != nil {
		return err
	}
	if checkErr == nil {
		fmt.Fprintln(stdio.Out, "Pipeline OK.")
		return nil
	}
	// The error, what it wraps where that says more, and the browser's last
	// words.
	lines := []string{checkErr.Error()}
	if cause := errors.Unwrap(checkErr); cause != nil && !strings.Contains(lines[0], cause.Error()) {
		lines = append(lines, cause.Error())
	}
	var browser *clippings.BrowserError
	if errors.As(checkErr, &browser) {
		if tail := strings.TrimSpace(string(browser.Stderr)); tail != "" {
			lines = append(lines, tail)
		}
	}
	return printed(strings.Join(lines, "\n"))
}
