package testkit_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func enqueue(t *testing.T, a *testkit.App, kind string, maxAttempts int) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.EnqueueJob(context.Background(), tx, kind, "{}", maxAttempts, a.Clock().Now())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestDrainJobs_RunsEveryReadyJobToItsEnd: a job that succeeds runs once,
// one that keeps failing runs until it has no attempts left, and the count
// is the attempts that ran.
func TestDrainJobs_RunsEveryReadyJobToItsEnd(t *testing.T) {
	a := testkit.New(t)
	runs := map[string]int{}
	a.JobHandlers["ok"] = jobs.Handler{
		Run: func(context.Context, jobs.Job) error { runs["ok"]++; return nil }, Timeout: time.Minute,
	}
	a.JobHandlers["bad"] = jobs.Handler{
		Run: func(context.Context, jobs.Job) error { runs["bad"]++; return errors.New("no") }, Timeout: time.Minute,
	}
	enqueue(t, a, "ok", 2)
	enqueue(t, a, "bad", 2)
	if n := a.DrainJobs(t); n != 3 || runs["ok"] != 1 || runs["bad"] != 2 {
		t.Errorf("drained %d, runs %v", n, runs)
	}
	if n := a.DrainJobs(t); n != 0 {
		t.Errorf("a drained queue ran %d", n)
	}
}

// TestDrainJobs_FailsOnAQueueError: the worker's own error fails the test.
func TestDrainJobs_FailsOnAQueueError(t *testing.T) {
	ft := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		testkit.DrainJobs(ft, context.Background(), &jobs.Worker{})
	}()
	<-done
	if !ft.failed {
		t.Error("a worker without its parts did not fail the test")
	}
}

// TestDrainJobs_StopsAQueueThatNeverEmpties: a job that queues another of
// its kind every run fails the test instead of looping forever.
func TestDrainJobs_StopsAQueueThatNeverEmpties(t *testing.T) {
	a := testkit.New(t)
	a.JobHandlers["again"] = jobs.Handler{
		Run: func(ctx context.Context, j jobs.Job) error {
			return a.Store.Write(ctx, func(tx *store.Tx) error {
				return store.EnqueueJob(ctx, tx, "again", "{}", 1, a.Clock().Now())
			})
		},
		Timeout: time.Minute,
	}
	enqueue(t, a, "again", 1)
	ft := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.DrainJobs(ft)
	}()
	<-done
	if !ft.failed {
		t.Error("an endless queue did not fail the test")
	}
}

// fatalRecorder records Fatalf instead of failing, and ends the goroutine
// as t.Fatalf would.
type fatalRecorder struct {
	testing.TB
	failed bool
}

func (f *fatalRecorder) Helper() {}

func (f *fatalRecorder) Fatalf(string, ...any) {
	f.failed = true
	runtime.Goexit()
}
