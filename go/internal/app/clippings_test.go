package app_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func write(t *testing.T, a *testkit.App, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return fn(tx.Context(), tx) }); err != nil {
		t.Fatal(err)
	}
}

// screenshotsDue is the 02:00 schedule's condition on an app with the switch
// set and the last check passed or not.
func screenshotsDue(t *testing.T, enabled, installed bool, opts ...testkit.Option) bool {
	t.Helper()
	a := testkit.New(t, opts...)
	f := a.Screenshots()
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		if err := f.SetEnabled(ctx, tx, enabled); err != nil {
			return err
		}
		return f.SaveCheck(ctx, tx, clippings.CheckRecord{OK: installed})
	})
	due, err := a.ScreenshotsDue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return due
}

func TestScreenshotScheduleGuard_SkipsTheDailyClippingsScreenshotRunWhenTheToolchainIsNotInstalledEvenIfEnabled(t *testing.T) {
	if screenshotsDue(t, true, false) {
		t.Error("due with no working browser")
	}
}

func TestScreenshotScheduleGuard_RunsTheDailyClippingsScreenshotWhenBothEnabledAndInstalled(t *testing.T) {
	if !screenshotsDue(t, true, true) {
		t.Error("not due")
	}
	// routes/console.php's demo condition.
	if screenshotsDue(t, true, true, testkit.WithDemo()) {
		t.Error("due in demo mode")
	}
}

func TestScreenshotScheduleGuard_SkipsTheDailyClippingsScreenshotWhenDisabledRegardlessOfInstallState(t *testing.T) {
	for _, installed := range []bool{true, false} {
		if screenshotsDue(t, false, installed) {
			t.Errorf("due while switched off (installed %v)", installed)
		}
	}
}

// started is an app that has done serve's screenshot start-up, with a
// clipping or not.
func started(t *testing.T, clipping bool, opts ...testkit.Option) *testkit.App {
	t.Helper()
	a := testkit.New(t, opts...)
	if clipping {
		a.CreateClipping(t, a.CreateMemory(t).ID, "http://example.com/")
	}
	start(t, a)
	return a
}

func start(t *testing.T, a *testkit.App) {
	t.Helper()
	if err := a.StartScreenshots(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, a *testkit.App) (state, message string) {
	t.Helper()
	s, err := a.Screenshots().Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if s.Message != nil {
		message = *s.Message
	}
	return s.State, message
}

func TestServe_FirstStartChecksChromium(t *testing.T) {
	a := started(t, true, testkit.WithBrowser(testkit.NewBrowser()))
	if state, message := status(t, a); state != "queued" || message != "Waiting for worker\u2026" {
		t.Errorf("status %q %q", state, message)
	}
	// A restart before the job ran queues no second one.
	start(t, a)
	if n := a.DrainJobs(t); n != 1 {
		t.Errorf("%d jobs ran", n)
	}
	r, ok, err := a.Screenshots().LastCheck(context.Background())
	if err != nil || !ok || !r.OK || r.Version != "Chromium 1.2.3" {
		t.Errorf("record %+v, %v, %v", r, ok, err)
	}
	if state, message := status(t, a); state != "success" || message != "Chromium works." {
		t.Errorf("status %q %q", state, message)
	}
	// Checked once: the next start queues nothing.
	start(t, a)
	if n := a.DrainJobs(t); n != 0 {
		t.Errorf("%d jobs after the check", n)
	}
}

// A restart long after the check was queued, or after a server died during
// it, finds its status stuck or forgotten but its job still there.
func TestServe_ARestartKeepsTheOneCheck(t *testing.T) {
	for _, c := range []struct {
		running bool
		later   time.Duration
		state   string
	}{
		{false, 20 * time.Minute, "stuck"},
		{true, 20 * time.Minute, "stuck"},
		{false, 2 * time.Hour, "idle"},
		{true, 2 * time.Hour, "idle"},
	} {
		t.Run(fmt.Sprintf("running %v, %s", c.running, c.state), func(t *testing.T) {
			a := started(t, true, testkit.WithBrowser(testkit.NewBrowser()))
			if c.running {
				write(t, a, func(ctx context.Context, tx *store.Tx) error {
					if _, _, err := store.ClaimJob(ctx, tx, a.Clock().Now()); err != nil {
						return err
					}
					return a.Screenshots().Mark(ctx, tx, clippings.StateRunning, "")
				})
			}
			a.Clock().Advance(c.later)
			if state, _ := status(t, a); state != c.state {
				t.Fatalf("status %q before the restart", state)
			}
			start(t, a)
			if state, _ := status(t, a); state != "queued" {
				t.Errorf("status %q", state)
			}
			if _, _, err := jobs.Recover(context.Background(), a.Store, a.Clock().Now(), a.JobHandlers); err != nil {
				t.Fatal(err)
			}
			if n := a.DrainJobs(t); n != 1 {
				t.Errorf("%d checks ran", n)
			}
		})
	}
}

// A server with no browser learns it without an error, and so without mail.
func TestServe_ACheckWithoutABrowserIsNoError(t *testing.T) {
	a := started(t, true)
	if n := a.DrainJobs(t); n != 1 {
		t.Fatalf("%d jobs ran", n)
	}
	state, message := status(t, a)
	if state != "failed" || !strings.Contains(message, "no Chromium or Google Chrome found") {
		t.Errorf("status %q %q", state, message)
	}
	if logs := a.Logs(); !strings.Contains(logs, "The Chromium check failed") || strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("logs:\n%s", logs)
	}
	var job string
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT state FROM jobs`).Scan(&job); err != nil || job != "done" {
		t.Errorf("job %q, %v", job, err)
	}
}

func TestServe_NoCheckIsQueued(t *testing.T) {
	browser := testkit.WithBrowser(testkit.NewBrowser())
	for name, a := range map[string]*testkit.App{
		"nothing to screenshot": started(t, false, browser),
		"demo":                  started(t, true, browser, testkit.WithDemo()),
	} {
		if n := a.DrainJobs(t); n != 0 {
			t.Errorf("%s: %d jobs", name, n)
		}
	}
	off := testkit.New(t, browser)
	off.CreateClipping(t, off.CreateMemory(t).ID, "http://example.com/")
	write(t, off, func(ctx context.Context, tx *store.Tx) error { return off.Screenshots().SetEnabled(ctx, tx, false) })
	start(t, off)
	if n := off.DrainJobs(t); n != 0 {
		t.Errorf("switched off: %d jobs", n)
	}
}

// The check that switching screenshots on queues does nothing once they are
// switched off again, and an interrupted one records nothing.
func TestCheckChromiumJob(t *testing.T) {
	a := started(t, false, testkit.WithBrowser(testkit.NewBrowser()))
	f := a.Screenshots()
	run := a.JobHandlers["chromium_check"].Run
	write(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := f.Reserve(ctx, tx); err != nil {
			return err
		}
		return f.SetEnabled(ctx, tx, false)
	})
	if err := run(context.Background(), jobs.Job{Payload: `{"auto_enable":true}`}); err != nil {
		t.Fatal(err)
	}
	if state, _ := status(t, a); state != "idle" {
		t.Errorf("status %q", state)
	}
	if _, ok, _ := f.LastCheck(context.Background()); ok {
		t.Error("checked all the same")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := run(ctx, jobs.Job{Payload: `{"auto_enable":false}`}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if _, ok, _ := f.LastCheck(context.Background()); ok {
		t.Error("an interrupted check was recorded")
	}
}

func TestCheckChromiumJob_WhatItRecords(t *testing.T) {
	browser := testkit.NewBrowser()
	run := func(t *testing.T, ctx context.Context, a *testkit.App, payload string) error {
		t.Helper()
		return a.JobHandlers["chromium_check"].Run(ctx, jobs.Job{Payload: payload})
	}
	checked := func(a *testkit.App) (clippings.CheckRecord, bool) {
		r, ok, _ := a.Screenshots().LastCheck(context.Background())
		return r, ok
	}

	t.Run("nothing when the worker stops during it", func(t *testing.T) {
		a := started(t, false, testkit.WithBrowser(browser))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		browser.Capture = func(context.Context, clippings.Shot) error {
			cancel()
			return context.Canceled
		}
		if err := run(t, ctx, a, `{}`); !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
		if r, ok := checked(a); ok {
			t.Errorf("recorded %+v", r)
		}
	})
	t.Run("nothing when the browser never got its turn", func(t *testing.T) {
		a := started(t, true, testkit.WithBrowser(browser))
		browser.Capture = func(context.Context, clippings.Shot) error {
			return fmt.Errorf("%w for chrome: %w", proc.ErrHeavyWait, context.DeadlineExceeded)
		}
		if n := a.DrainJobs(t); n != 1 {
			t.Fatalf("%d jobs ran", n)
		}
		if r, ok := checked(a); ok {
			t.Errorf("recorded %+v", r)
		}
		if state, message := status(t, a); state != "failed" || !strings.Contains(message, "could not start") || !strings.Contains(message, "Run the check again.") {
			t.Errorf("status %q %q", state, message)
		}
		start(t, a)
		if state, _ := status(t, a); state != "queued" {
			t.Errorf("the next start left it %q", state)
		}
	})
	t.Run("a failure past the job's time", func(t *testing.T) {
		a := started(t, false, testkit.WithBrowser(browser))
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		browser.Capture = func(context.Context, clippings.Shot) error {
			<-ctx.Done()
			return ctx.Err()
		}
		if err := run(t, ctx, a, `{}`); err != nil {
			t.Errorf("err %v", err)
		}
		if r, ok := checked(a); !ok || r.OK {
			t.Errorf("recorded %+v, %v", r, ok)
		}
	})
	t.Run("an asked-for check while switched off", func(t *testing.T) {
		a := started(t, false, testkit.WithBrowser(testkit.NewBrowser()))
		write(t, a, func(ctx context.Context, tx *store.Tx) error { return a.Screenshots().SetEnabled(ctx, tx, false) })
		if err := run(t, context.Background(), a, `{"auto_enable":false}`); err != nil {
			t.Fatal(err)
		}
		if r, ok := checked(a); !ok || !r.OK {
			t.Errorf("recorded %+v, %v", r, ok)
		}
	})
}

// A server killed during the check runs it again when it starts, and one
// killed twice leaves nothing that says a check is running.
func TestServe_ACheckCutOffByAKillRunsAgain(t *testing.T) {
	for _, attempts := range []int{1, 2} {
		a := started(t, true, testkit.WithBrowser(testkit.NewBrowser()))
		write(t, a, func(ctx context.Context, tx *store.Tx) error {
			if err := a.Screenshots().Mark(ctx, tx, clippings.StateRunning, "Checking"); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'running', attempts = ?`, attempts)
			return err
		})
		// serve's order.
		start(t, a)
		requeued, failed, err := jobs.Recover(context.Background(), a.Store, a.Clock().Now(), a.JobHandlers)
		if err != nil {
			t.Fatal(err)
		}
		state, _ := status(t, a)
		if attempts == 1 {
			if requeued != 1 || a.DrainJobs(t) != 1 {
				t.Errorf("requeued %d, failed %d", requeued, failed)
			}
			if state, _ := status(t, a); state != "success" {
				t.Errorf("status %q after the second run", state)
			}
		} else if failed != 1 || state != "idle" {
			t.Errorf("requeued %d, failed %d, status %q", requeued, failed, state)
		}
	}
}
