package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
)

// The job that checks the browser. It stands where PHP's package install
// does, so phase 9's settings queue it too.
const (
	checkJobKind    = "chromium_check"
	checkJobTimeout = 120 * time.Second
)

// Screenshotter captures the screenshots of web clippings. It needs the
// app's work folder (Options.Tmp): captures run under tmp/<pid>/chromium/.
func (a *App) Screenshotter() *clippings.Screenshotter {
	return &clippings.Screenshotter{
		DB: a.Store, Data: a.Data, DataDir: a.Config.DataDir, WorkDir: a.Tmp + "/chromium",
		Browser: a.Browser, Net: a.Net, Removals: a.Removals, Now: a.Clock.Now, Rand: a.Rand, Log: a.Logger,
	}
}

// Screenshots is the screenshot feature's switch and status.
func (a *App) Screenshots() *clippings.Feature {
	return &clippings.Feature{DB: a.Store, Now: a.Clock.Now, Log: a.Logger}
}

// ScreenshotsDue is the condition of the 02:00 screenshot run
// (routes/console.php): switched on, a browser that passed its check, and no
// demo mode.
func (a *App) ScreenshotsDue(ctx context.Context) (bool, error) {
	due, err := a.Screenshots().ScheduleDue(ctx)
	return a.Demo.ScreenshotsAllowed(due), err
}

// StartScreenshots registers the browser check and queues one when there are
// clippings to screenshot and the browser was never checked: a first start on
// imported data. A new install is not checked, as PHP installs nothing until
// asked.
func (a *App) StartScreenshots(ctx context.Context) error {
	if a.Tmp == "" {
		return errors.New("app: screenshots need the app's work folder (Options.Tmp)")
	}
	a.JobHandlers[checkJobKind] = jobs.Handler{Run: a.checkChromium, Timeout: checkJobTimeout}

	f := a.Screenshots()
	if !a.Demo.ScreenshotsAllowed(f.Enabled(ctx)) {
		return nil
	}
	if _, checked, err := f.LastCheck(ctx); err != nil || checked {
		return err
	}
	if any, err := store.AnyLiveClipping(ctx, a.Store.Read()); err != nil || !any {
		return err
	}
	return a.Store.Write(ctx, func(tx *store.Tx) error {
		// One already queued stays the only one.
		if ok, err := f.Reserve(tx.Context(), tx); err != nil || !ok {
			return err
		}
		return store.EnqueueJob(tx.Context(), tx, checkJobKind, `{"auto_enable":false}`, 1, a.Clock.Now())
	})
}

// checkChromium is the chromium_check job. A browser that is missing or does
// not work is its answer, not its failure: it is logged as a warning, so a
// server without one sends no error mail.
func (a *App) checkChromium(ctx context.Context, j jobs.Job) error {
	var p struct {
		AutoEnable bool `json:"auto_enable"`
	}
	if err := json.Unmarshal([]byte(j.Payload), &p); err != nil {
		return jobs.Permanent(fmt.Errorf("app: the chromium_check payload: %w", err))
	}
	f := a.Screenshots()
	// Queued by switching screenshots on, which was undone meanwhile
	// (InstallScreenshotsJob with autoEnable).
	if p.AutoEnable && !f.Enabled(ctx) {
		return a.Store.Write(ctx, func(tx *store.Tx) error { return f.Clear(tx.Context(), tx) })
	}
	if err := a.Store.Write(ctx, func(tx *store.Tx) error {
		return f.Mark(tx.Context(), tx, clippings.StateRunning, "Checking Chromium\u2026")
	}); err != nil {
		return err
	}
	record, checkErr := a.Screenshotter().Check(ctx)
	// A stopping worker queues the job again.
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	state, message := clippings.StateSuccess, "Chromium works."
	if checkErr != nil {
		state, message = clippings.StateFailed, record.Message
		a.Logger.Warn("The Chromium check failed", "error", record.Message)
	}
	// Past the job's time the result is still recorded.
	return a.Store.Write(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		if err := f.SaveCheck(tx.Context(), tx, record); err != nil {
			return err
		}
		return f.Mark(tx.Context(), tx, state, message)
	})
}

// CloseCommand is CloseRunning for a command that had a work folder, which it
// removes: nothing of the command is left running.
func (a *App) CloseCommand() error {
	return a.close(context.Background(), false, true)
}
