package jobs_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
)

// running starts RunOnce in the background and waits until the handler says
// it has started.
func running(t *testing.T, w *jobs.Worker, started <-chan struct{}) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := w.RunOnce(context.Background())
		done <- err
	}()
	receive(t, started, "the job to start")
	return done
}

func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(30 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// TestWorker_PauseRequeuesTheRunningJob: a paused job is no failed attempt,
// on its last attempt too, and no job is taken until Resume.
func TestWorker_PauseRequeuesTheRunningJob(t *testing.T) {
	started := make(chan struct{}, 1)
	var runs, hooks atomic.Int32
	var causes []string
	w, logs := newWorker(t, map[string]jobs.Handler{"probe": {
		Run: func(ctx context.Context, _ jobs.Job) error {
			if runs.Add(1) > 1 {
				return nil
			}
			started <- struct{}{}
			<-ctx.Done()
			return jobs.Permanent(errors.New("interrupted"))
		},
		Failed:  recordKV(&hooks, &causes),
		Timeout: time.Hour,
	}})
	id := enqueue(t, w.DB, "probe", "{}", 1)
	done := running(t, w, started)

	if err := w.Pause(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Recorded by the time Pause returns.
	if j := job(t, w.DB, id); j.State != store.JobQueued || j.Attempts != 0 || j.LastError.Valid {
		t.Errorf("after the pause: %+v", j)
	}
	if err := receive(t, done, "RunOnce"); err != nil {
		t.Fatal(err)
	}
	if ran, err := w.RunOnce(context.Background()); ran || err != nil {
		t.Errorf("a paused worker ran: %v %v", ran, err)
	}
	if n := len(logs.errorRecords(t)); n != 0 || hooks.Load() != 0 {
		t.Errorf("%d error records, %d hooks", n, hooks.Load())
	}

	w.Resume()
	runOnce(t, w)
	if j := job(t, w.DB, id); j.State != store.JobDone || j.Attempts != 1 {
		t.Errorf("after the resume: %+v", j)
	}
}

// TestWorker_PauseGivesUpOnAJobThatDoesNotStop: the caller's deadline ends
// the wait, and the worker stays paused.
func TestWorker_PauseGivesUpOnAJobThatDoesNotStop(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	w, _ := newWorker(t, map[string]jobs.Handler{"probe": {
		Run:     func(context.Context, jobs.Job) error { started <- struct{}{}; <-release; return nil },
		Timeout: time.Hour,
	}})
	id := enqueue(t, w.DB, "probe", "{}", 2)
	enqueue(t, w.DB, "probe", "{}", 2)
	done := running(t, w, started)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := w.Pause(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Pause: %v", err)
	}
	close(release)
	if err := receive(t, done, "RunOnce"); err != nil {
		t.Fatal(err)
	}
	// It finished its work, so it is done; the next one waits.
	if j := job(t, w.DB, id); j.State != store.JobDone {
		t.Errorf("job %+v", j)
	}
	if ran, err := w.RunOnce(context.Background()); ran || err != nil {
		t.Errorf("a paused worker ran: %v %v", ran, err)
	}
}

func TestWorker_PausedClaimsNothing(t *testing.T) {
	var paused atomic.Bool
	paused.Store(true)
	w, _ := newWorker(t, map[string]jobs.Handler{"probe": {
		Run: func(context.Context, jobs.Job) error { return nil }, Timeout: time.Minute,
	}})
	w.Paused = paused.Load
	id := enqueue(t, w.DB, "probe", "{}", 2)
	// An idle worker is paused at once.
	if err := w.Pause(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.Resume()
	if ran, err := w.RunOnce(context.Background()); ran || err != nil {
		t.Errorf("ran %v, %v", ran, err)
	}
	if j := job(t, w.DB, id); j.State != store.JobQueued || j.Attempts != 0 {
		t.Errorf("job %+v", j)
	}
	paused.Store(false)
	runOnce(t, w)
}

// TestWorker_AnOutcomeThatCannotBeWrittenIsNotTriedAgain: only a busy
// database is waited for. Any other failure would repeat until the stop.
func TestWorker_AnOutcomeThatCannotBeWrittenIsNotTriedAgain(t *testing.T) {
	w, logs := newWorker(t, nil)
	w.Handlers = map[string]jobs.Handler{"probe": {
		Run: func(context.Context, jobs.Job) error {
			return w.DB.Write(context.Background(), func(tx *store.Tx) error {
				_, err := tx.ExecContext(tx.Context(), `DELETE FROM jobs`)
				return err
			})
		},
		Timeout: time.Minute,
	}}
	w.SetSettleRetry(time.Hour)
	enqueue(t, w.DB, "probe", "{}", 2)
	done := make(chan error, 1)
	go func() {
		_, err := w.RunOnce(context.Background())
		done <- err
	}()
	if err := receive(t, done, "RunOnce"); err == nil || !strings.Contains(err.Error(), "no longer running") {
		t.Errorf("RunOnce: %v", err)
	}
	if strings.Contains(logs.String(), "trying again") {
		t.Error("it was tried again")
	}
}

// holdWrite takes db's write lock until the returned release.
func holdWrite(t *testing.T, db *store.DB) (release func()) {
	t.Helper()
	held, free, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- db.WriteFor(context.Background(), time.Minute, func(*store.Tx) error {
			close(held)
			<-free
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatal(err)
	}
	return func() {
		close(free)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// TestWorker_WritesAnOutcomeAgainWhileTheDatabaseIsBusy: an outcome the
// database cannot take yet is kept, so the job is not left running: within
// one process (the deadline) and against another one's lock (SQLite's busy
// answer, after its 5 s).
func TestWorker_WritesAnOutcomeAgainWhileTheDatabaseIsBusy(t *testing.T) {
	for _, c := range []struct {
		name string
		// lock takes the write lock and returns its release.
		lock    func(t *testing.T, db *store.DB) func()
		timeout time.Duration
	}{
		{"a write of this process", holdWrite, 20 * time.Millisecond},
		{"another process's write", func(t *testing.T, db *store.DB) func() {
			other, err := store.Open(context.Background(), db.Path(), db.Driver(), store.Options{Now: func() time.Time { return now }})
			if err != nil {
				t.Fatal(err)
			}
			release := holdWrite(t, other)
			return func() { release(); other.Close() }
		}, time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			release := make(chan func(), 1)
			w, logs := newWorker(t, nil)
			w.Handlers = map[string]jobs.Handler{"probe": {
				Run:     func(context.Context, jobs.Job) error { release <- c.lock(t, w.DB); return nil },
				Timeout: time.Minute,
			}}
			w.SetSettleRetry(time.Millisecond)
			w.SetSettleTimeout(c.timeout)
			id := enqueue(t, w.DB, "probe", "{}", 2)
			done := make(chan error, 1)
			go func() {
				_, err := w.RunOnce(context.Background())
				done <- err
			}()
			unlock := receive(t, release, "the lock")
			deadline := time.Now().Add(30 * time.Second)
			for !strings.Contains(logs.String(), "trying again") {
				if time.Now().After(deadline) {
					t.Fatal("no retry was logged")
				}
				time.Sleep(5 * time.Millisecond)
			}
			unlock()
			if err := receive(t, done, "RunOnce"); err != nil {
				t.Fatal(err)
			}
			if j := job(t, w.DB, id); j.State != store.JobDone {
				t.Errorf("job %+v", j)
			}
		})
	}
}

// TestWorker_AStopMakesOneLastTryAtAnOutcome: a stopping worker does not
// wait for a database that stays busy.
func TestWorker_AStopMakesOneLastTryAtAnOutcome(t *testing.T) {
	release := make(chan func(), 1)
	w, logs := newWorker(t, nil)
	w.Handlers = map[string]jobs.Handler{"probe": {
		Run:     func(context.Context, jobs.Job) error { release <- holdWrite(t, w.DB); return nil },
		Timeout: time.Minute,
	}}
	w.SetSettleRetry(time.Hour)
	w.SetSettleTimeout(20 * time.Millisecond)
	id := enqueue(t, w.DB, "probe", "{}", 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := w.RunOnce(ctx)
		done <- err
	}()
	unlock := receive(t, release, "the lock")
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(logs.String(), "trying again") {
		if time.Now().After(deadline) {
			t.Fatal("no retry was logged")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := receive(t, done, "RunOnce"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("RunOnce: %v", err)
	}
	unlock()
	if j := job(t, w.DB, id); j.State != store.JobRunning {
		t.Errorf("job %+v", j)
	}
}
