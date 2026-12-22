package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/cron"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
)

const (
	// scheduledClippings is --limit's default, which routes/console.php
	// leaves as it is.
	scheduledClippings = 10
	// finishedJobsKept is how long a done or failed job's row stays, to be
	// read after a problem.
	finishedJobsKept = 7 * 24 * time.Hour
)

// Scheduler is routes/console.php's schedule in its order, plus the
// housekeeping PHP's session lottery and cache do (architecture 8.2). Times
// are UTC, and no task starts in maintenance mode. The screenshot task needs
// the app's work folder (Options.Tmp).
func (a *App) Scheduler() (*jobs.Scheduler, error) {
	s := &jobs.Scheduler{Now: a.Clock.Now, Paused: a.InMaintenance, Logger: a.Logger}
	var errs []error
	add := func(name, expr string, run func(context.Context) error, when func(context.Context) (bool, error)) {
		schedule, err := cron.Parse(expr)
		if err != nil {
			errs = append(errs, fmt.Errorf("app: the schedule of %s: %w", name, err))
		}
		s.Tasks = append(s.Tasks, jobs.Task{Name: name, Schedule: schedule, Run: run, When: when})
	}
	if a.Demo.ContentFetchScheduled() {
		add("clippings fetch-content", "0 1 * * *", a.fetchDueContent, nil)
	}
	if a.Demo.On() {
		add("demo reset", a.Demo.ResetSchedule(), func(ctx context.Context) error {
			return a.ResetDemo(ctx, ResetOptions{Automatic: true})
		}, nil)
	}
	add("clippings screenshot", "0 2 * * *", a.captureDueScreenshots, a.ScreenshotsDue)
	add("uploads cleanup", "0 3 * * *", func(ctx context.Context) error {
		_, err := a.Uploads.Cleanup(ctx, a.Config.Uploads.SessionTTL)
		return err
	}, nil)
	add("devices prune", "30 3 * * *", func(ctx context.Context) error {
		_, err := a.Auth.PruneExpiredDevices(ctx)
		return err
	}, nil)
	add("invites purge", "0 4 * * *", func(ctx context.Context) error {
		_, err := a.Auth.PurgeExpiredInvites(ctx)
		return err
	}, nil)
	add("housekeeping", "30 4 * * *", a.Housekeep, nil)
	return s, errors.Join(errs...)
}

// fetchDueContent is the scheduled `clippings:fetch-content`: a clipping
// that fails is logged by the fetcher and does not fail the task.
func (a *App) fetchDueContent(ctx context.Context) error {
	_, err := a.Fetcher().Run(ctx, scheduledClippings, clippings.Progress{
		Found: func(int) error { return nil },
		Item:  func(string, clippings.Outcome, error) error { return nil },
	})
	return err
}

// captureDueScreenshots is the scheduled `clippings:screenshot`, which waits
// for a run of the command already under way.
func (a *App) captureDueScreenshots(ctx context.Context) error {
	_, err := a.Screenshotter().Run(ctx, scheduledClippings, false, clippings.ShotProgress{
		Found: func(int) error { return nil },
		Item:  func(string, clippings.ShotOutcome, error) error { return nil },
	})
	return err
}

// Housekeep removes the sessions and cached values that have expired and the
// jobs finished more than a week ago, and sweeps the work folders of gone
// processes.
func (a *App) Housekeep(ctx context.Context) error {
	now := a.Clock.Now()
	err := a.Store.Write(ctx, func(tx *store.Tx) error {
		// A session seen exactly one lifetime ago still loads.
		if _, err := store.DeleteExpiredSessions(tx.Context(), tx, now.Add(-a.Config.SessionLifetime).Unix()-1); err != nil {
			return err
		}
		if _, err := store.DeleteExpiredKV(tx.Context(), tx, now); err != nil {
			return err
		}
		_, err := store.DeleteFinishedJobs(tx.Context(), tx, now.Add(-finishedJobsKept).Unix())
		return err
	})
	a.sweep()
	return err
}
