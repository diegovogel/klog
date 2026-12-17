package testkit

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/media"
)

// maxDrainedJobs stops DrainJobs on a queue that never empties (a handler
// that queues itself).
const maxDrainedJobs = 1000

// DrainJobs runs the app's queued jobs with its JobHandlers until none is
// ready, like Laravel's sync queue, and returns how many attempts ran. A
// retried job is ready again at once (the clock does not move), so a
// failing job runs until it has no attempts left. The worker's own errors
// fail the test.
func (a *App) DrainJobs(t testing.TB) int {
	t.Helper()
	return DrainJobs(t, context.Background(), a.Worker())
}

// DrainJobs runs w until no job is ready and returns how many attempts
// ran.
func DrainJobs(t testing.TB, ctx context.Context, w *jobs.Worker) int {
	t.Helper()
	for n := 0; n < maxDrainedJobs; n++ {
		ran, err := w.RunOnce(ctx)
		if err != nil {
			t.Fatalf("testkit: DrainJobs: %v", err)
		}
		if !ran {
			return n
		}
	}
	t.Fatalf("testkit: DrainJobs: still jobs ready after %d attempts", maxDrainedJobs)
	return maxDrainedJobs
}

// StartMediaOn starts the app's media conversions as serve does
// (app.StartMedia), with the programs found on searchPath ("" finds none)
// and run through the real runner, and returns the engine report.
func (a *App) StartMediaOn(t testing.TB, searchPath string) media.EngineReport {
	t.Helper()
	rep, err := a.StartMedia(context.Background(), app.MediaOptions{SearchPath: searchPath})
	if err != nil {
		t.Fatalf("testkit: StartMedia: %v", err)
	}
	return rep
}
