package jobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// now is the time of every test: testkit's clock, which the jobs fixtures
// and the worker read.
var now = testkit.Start

// logBuffer is a log sink safe for the worker's goroutine.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// records are the JSON records logged so far.
func (b *logBuffer) records(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// errorRecords are the records at error level.
func (b *logBuffer) errorRecords(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range b.records(t) {
		if r["level"] == "ERROR" {
			out = append(out, r)
		}
	}
	return out
}

func newWorker(t *testing.T, handlers map[string]jobs.Handler) (*jobs.Worker, *logBuffer) {
	t.Helper()
	logs := &logBuffer{}
	return &jobs.Worker{
		DB:       testkit.New(t).Store,
		Now:      func() time.Time { return now },
		Logger:   slog.New(slog.NewJSONHandler(logs, nil)),
		Handlers: handlers,
	}, logs
}

func enqueue(t *testing.T, db *store.DB, kind, payload string, maxAttempts int) int64 {
	t.Helper()
	var id int64
	err := db.Write(context.Background(), func(tx *store.Tx) error {
		if err := store.EnqueueJob(context.Background(), tx, kind, payload, maxAttempts, now); err != nil {
			return err
		}
		return tx.QueryRowContext(context.Background(), `SELECT max(id) FROM jobs`).Scan(&id)
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func job(t *testing.T, db *store.DB, id int64) store.Job {
	t.Helper()
	j, ok, err := store.JobByID(context.Background(), db.Read(), id)
	if err != nil || !ok {
		t.Fatalf("job %d: %v (found %v)", id, err, ok)
	}
	return j
}

func runOnce(t *testing.T, w *jobs.Worker) {
	t.Helper()
	ran, err := w.RunOnce(context.Background())
	if err != nil || !ran {
		t.Fatalf("RunOnce: ran %v, %v", ran, err)
	}
}

// claim makes a queued job running, as a worker that then died would.
func claim(t *testing.T, db *store.DB, attempts int) {
	t.Helper()
	for range attempts {
		err := db.Write(context.Background(), func(tx *store.Tx) error {
			j, ok, err := store.ClaimJob(context.Background(), tx, now)
			if err == nil && !ok {
				err = errors.New("no job to claim")
			}
			if err == nil && j.Attempts < attempts {
				_, err = store.RequeueJob(context.Background(), tx, j.ID, false)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// recordKV is a Failed hook that writes a kv row in the worker's Write, and
// counts its calls.
func recordKV(calls *atomic.Int32, causes *[]string) func(ctx context.Context, tx *store.Tx, j jobs.Job, cause error) error {
	return func(ctx context.Context, tx *store.Tx, j jobs.Job, cause error) error {
		calls.Add(1)
		*causes = append(*causes, cause.Error())
		if !store.InWrite(ctx) {
			return errors.New("the hook ran outside the Write")
		}
		return store.PutKV(ctx, tx, "failed:"+j.Payload, cause.Error(), time.Time{})
	}
}

func kv(t *testing.T, db *store.DB, key string) (string, bool) {
	t.Helper()
	v, ok, err := store.GetKV(context.Background(), db.Read(), key, now)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// TestWorker_RetriesWithoutBackoff: a failed attempt with attempts left is
// queued again, ready now (Laravel's database queue releases it with no
// delay), keeps its attempt and the error; the next RunOnce runs it again.
func TestWorker_RetriesWithoutBackoff(t *testing.T) {
	var runs []jobs.Job
	w, logs := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(ctx context.Context, j jobs.Job) error {
			runs = append(runs, j)
			if j.Attempts == 1 {
				return errors.New("ffmpeg exited with status 1")
			}
			if store.InWrite(ctx) {
				return errors.New("the handler ran inside a Write")
			}
			return nil
		},
		Timeout: time.Minute,
	}})
	id := enqueue(t, w.DB, "optimize_media", `{"media_id":7}`, 2)

	runOnce(t, w)
	j := job(t, w.DB, id)
	if j.State != store.JobQueued || j.Attempts != 1 || j.RunAfter != now.Unix() || j.LastError.V != "ffmpeg exited with status 1" || j.FinishedAt.Valid {
		t.Fatalf("after the failed attempt: %+v", j)
	}
	errs := logs.errorRecords(t)
	if len(errs) != 1 || errs[0]["msg"] != "ffmpeg exited with status 1" || errs[0]["err"] != "ffmpeg exited with status 1" ||
		errs[0]["job"] != "optimize_media" || errs[0]["job_id"] != float64(id) || errs[0]["attempt"] != float64(1) {
		t.Errorf("the failed attempt's report: %v", errs)
	}

	runOnce(t, w)
	j = job(t, w.DB, id)
	if j.State != store.JobDone || j.Attempts != 2 || !j.FinishedAt.Valid || j.FinishedAt.V != now.Unix() {
		t.Errorf("after the second attempt: %+v", j)
	}
	want := jobs.Job{ID: id, Kind: "optimize_media", Payload: `{"media_id":7}`, Attempts: 2, MaxAttempts: 2}
	if len(runs) != 2 || runs[1] != want {
		t.Errorf("runs %+v, want the second %+v", runs, want)
	}
	if ran, err := w.RunOnce(context.Background()); ran || err != nil {
		t.Errorf("an empty queue: ran %v, %v", ran, err)
	}
}

// TestWorker_FailsAfterMaxAttemptsAndRunsHook: the last failed attempt
// marks the job failed and runs the hook once, in the same Write.
func TestWorker_FailsAfterMaxAttemptsAndRunsHook(t *testing.T) {
	var calls atomic.Int32
	var causes []string
	w, logs := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run:     func(context.Context, jobs.Job) error { return errors.New("no decoder") },
		Failed:  recordKV(&calls, &causes),
		Timeout: time.Minute,
	}})
	id := enqueue(t, w.DB, "optimize_media", "a", 2)

	runOnce(t, w)
	if calls.Load() != 0 {
		t.Fatal("the hook ran with an attempt left")
	}
	runOnce(t, w)
	j := job(t, w.DB, id)
	if j.State != store.JobFailed || j.Attempts != 2 || j.LastError.V != "no decoder" || j.FinishedAt.V != now.Unix() {
		t.Errorf("job %+v", j)
	}
	if calls.Load() != 1 || causes[0] != "no decoder" {
		t.Errorf("hook calls %d, causes %q", calls.Load(), causes)
	}
	if v, ok := kv(t, w.DB, "failed:a"); !ok || v != "no decoder" {
		t.Errorf("the hook's write: %q %v", v, ok)
	}
	if n := len(logs.errorRecords(t)); n != 2 {
		t.Errorf("%d error records, want one per failed attempt", n)
	}
	if ran, err := w.RunOnce(context.Background()); ran || err != nil {
		t.Errorf("a failed job ran again: %v %v", ran, err)
	}
}

// TestWorker_PermanentSkipsRetry: a jobs.Permanent failure fails the job at its
// first attempt, attempts left or not.
func TestWorker_PermanentSkipsRetry(t *testing.T) {
	var calls atomic.Int32
	var causes []string
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(context.Context, jobs.Job) error {
			return jobs.Permanent(errors.New("ffmpeg is not installed"))
		},
		Failed:  recordKV(&calls, &causes),
		Timeout: time.Minute,
	}})
	id := enqueue(t, w.DB, "optimize_media", "p", 3)
	runOnce(t, w)
	if j := job(t, w.DB, id); j.State != store.JobFailed || j.Attempts != 1 || j.LastError.V != "ffmpeg is not installed" {
		t.Errorf("job %+v", j)
	}
	if calls.Load() != 1 {
		t.Errorf("hook calls %d", calls.Load())
	}
	if jobs.Permanent(nil) != nil {
		t.Error("jobs.Permanent(nil) is not nil")
	}
	wrapped := errors.New("inner")
	if p := jobs.Permanent(wrapped); !errors.Is(p, wrapped) || !jobs.IsPermanent(errors.Join(errors.New("x"), p)) {
		t.Error("jobs.Permanent does not wrap, or is lost when wrapped")
	}
}

// TestWorker_PanicIsAFailure: a handler's panic is recovered into a failed
// attempt, reported with its stack.
func TestWorker_PanicIsAFailure(t *testing.T) {
	w, logs := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run:     func(context.Context, jobs.Job) error { panic("boom") },
		Timeout: time.Minute,
	}})
	id := enqueue(t, w.DB, "optimize_media", "", 2)
	runOnce(t, w)
	if j := job(t, w.DB, id); j.State != store.JobQueued || j.Attempts != 1 || j.LastError.V != "panic: boom" {
		t.Errorf("job %+v", j)
	}
	errs := logs.errorRecords(t)
	if len(errs) != 1 || errs[0]["msg"] != "panic: boom" || !strings.Contains(errs[0]["stack"].(string), "worker_test.go") {
		t.Errorf("report %v", errs)
	}
}

// TestWorker_TimeoutIsAFailure: an attempt past its kind's deadline is a
// failed attempt that says so; the job is retried, not requeued with a
// refund.
func TestWorker_TimeoutIsAFailure(t *testing.T) {
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(ctx context.Context, _ jobs.Job) error {
			<-ctx.Done()
			return ctx.Err()
		},
		Timeout: 50 * time.Millisecond,
	}})
	id := enqueue(t, w.DB, "optimize_media", "", 2)
	runOnce(t, w)
	j := job(t, w.DB, id)
	if j.State != store.JobQueued || j.Attempts != 1 ||
		j.LastError.V != "optimize_media job timed out after 50ms: context deadline exceeded" {
		t.Errorf("job %+v", j)
	}
}

// TestWorker_ShutdownRequeuesWithAttemptRefunded (architecture 8.3 step
// 3): the running job's context ends with the worker's, and the job goes
// back to the queue as it was, its attempt taken back, nothing reported.
func TestWorker_ShutdownRequeuesWithAttemptRefunded(t *testing.T) {
	started := make(chan struct{})
	var calls atomic.Int32
	var causes []string
	w, logs := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(ctx context.Context, _ jobs.Job) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		Failed:  recordKV(&calls, &causes),
		Timeout: time.Hour,
	}})
	w.Poll = time.Hour
	id := enqueue(t, w.DB, "optimize_media", "s", 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	<-started
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
	j := job(t, w.DB, id)
	if j.State != store.JobQueued || j.Attempts != 0 || j.LastError.Valid || j.FinishedAt.Valid {
		t.Errorf("job %+v", j)
	}
	if calls.Load() != 0 || len(logs.errorRecords(t)) != 0 {
		t.Errorf("a stopped job counted as a failure: hook %d, logs %v", calls.Load(), logs.records(t))
	}
}

// TestWorker_JobFinishingAtShutdownIsDone: a job that succeeds as the
// worker stops is recorded done, in a Write the stop does not cancel.
func TestWorker_JobFinishingAtShutdownIsDone(t *testing.T) {
	started := make(chan struct{})
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(ctx context.Context, _ jobs.Job) error {
			close(started)
			<-ctx.Done()
			return nil
		},
		Timeout: time.Hour,
	}})
	w.Poll = time.Hour
	id := enqueue(t, w.DB, "optimize_media", "", 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	<-started
	cancel()
	<-done
	if j := job(t, w.DB, id); j.State != store.JobDone || j.Attempts != 1 {
		t.Errorf("job %+v", j)
	}
}

// TestWorker_WakeStartsAJobBeforeThePoll: a nudge ends the empty queue's
// wait at once.
func TestWorker_WakeStartsAJobBeforeThePoll(t *testing.T) {
	ran := make(chan int64, 1)
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run:     func(_ context.Context, j jobs.Job) error { ran <- j.ID; return nil },
		Timeout: time.Minute,
	}})
	wake := make(chan struct{}, 1)
	w.Wake, w.Poll = wake, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	// Let the worker find the queue empty and start waiting.
	time.Sleep(50 * time.Millisecond)
	id := enqueue(t, w.DB, "optimize_media", "", 2)
	wake <- struct{}{}
	select {
	case got := <-ran:
		if got != id {
			t.Errorf("ran job %d, want %d", got, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the nudged worker did not run the job")
	}
}

// TestWorker_PollFindsAJobWithoutAWake: with no nudge, the next poll runs
// the job.
func TestWorker_PollFindsAJobWithoutAWake(t *testing.T) {
	ran := make(chan struct{}, 1)
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run:     func(context.Context, jobs.Job) error { ran <- struct{}{}; return nil },
		Timeout: time.Minute,
	}})
	w.Poll = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	time.Sleep(50 * time.Millisecond)
	enqueue(t, w.DB, "optimize_media", "", 2)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the polling worker did not run the job")
	}
}

// TestWorker_RunsABacklogWithoutWaiting: after a job ends, the next ready
// one runs at once, with no nudge and no poll in between.
func TestWorker_RunsABacklogWithoutWaiting(t *testing.T) {
	ran := make(chan struct{}, 2)
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run:     func(context.Context, jobs.Job) error { ran <- struct{}{}; return nil },
		Timeout: time.Minute,
	}})
	w.Poll = time.Hour
	enqueue(t, w.DB, "optimize_media", "", 2)
	enqueue(t, w.DB, "optimize_media", "", 2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	for i := range 2 {
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
			t.Fatalf("job %d of the backlog did not run", i+1)
		}
	}
}

// TestWorker_UnknownKindFails: a job no handler runs fails at once.
func TestWorker_UnknownKindFails(t *testing.T) {
	w, logs := newWorker(t, nil)
	id := enqueue(t, w.DB, "chromium_check", "", 3)
	runOnce(t, w)
	if j := job(t, w.DB, id); j.State != store.JobFailed || j.Attempts != 1 ||
		j.LastError.V != `jobs: no handler for job kind "chromium_check"` {
		t.Errorf("job %+v", j)
	}
	if len(logs.errorRecords(t)) != 1 {
		t.Error("the failure was not reported")
	}
}

// TestWorker_HookFailureStillFailsTheJob: a hook that fails rolls its own
// writes back, but the job is still failed, not left running, and the
// hook's error is the worker's.
func TestWorker_HookFailureStillFailsTheJob(t *testing.T) {
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(context.Context, jobs.Job) error { return errors.New("bad input") },
		Failed: func(ctx context.Context, tx *store.Tx, j jobs.Job, _ error) error {
			if err := store.PutKV(ctx, tx, "hook", "x", time.Time{}); err != nil {
				return err
			}
			return errors.New("hook broke")
		},
		Timeout: time.Minute,
	}})
	id := enqueue(t, w.DB, "optimize_media", "", 1)
	ran, err := w.RunOnce(context.Background())
	if !ran || err == nil || !strings.Contains(err.Error(), "hook broke") {
		t.Fatalf("RunOnce: %v %v", ran, err)
	}
	if j := job(t, w.DB, id); j.State != store.JobFailed || j.LastError.V != "bad input" {
		t.Errorf("job %+v", j)
	}
	if _, ok := kv(t, w.DB, "hook"); ok {
		t.Error("the failed hook's write committed")
	}
}

// TestWorker_RefusesAnIncompleteWorker: nothing is claimed by a worker
// that could not run the job.
func TestWorker_RefusesAnIncompleteWorker(t *testing.T) {
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {Run: func(context.Context, jobs.Job) error { return nil }}})
	id := enqueue(t, w.DB, "optimize_media", "", 2)
	if ran, err := w.RunOnce(context.Background()); ran || err == nil || !strings.Contains(err.Error(), "Timeout") {
		t.Errorf("a handler without a deadline: %v %v", ran, err)
	}
	if ran, err := (&jobs.Worker{}).RunOnce(context.Background()); ran || err == nil {
		t.Errorf("an empty worker: %v %v", ran, err)
	}
	if j := job(t, w.DB, id); j.State != store.JobQueued || j.Attempts != 0 {
		t.Errorf("job %+v", j)
	}
}

// TestWorker_CancelledBeforeClaimRunsNothing: RunOnce with an ended
// context claims nothing and returns its error.
func TestWorker_CancelledBeforeClaimRunsNothing(t *testing.T) {
	w, _ := newWorker(t, map[string]jobs.Handler{"optimize_media": {
		Run: func(context.Context, jobs.Job) error { t.Error("ran"); return nil }, Timeout: time.Minute,
	}})
	id := enqueue(t, w.DB, "optimize_media", "", 2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ran, err := w.RunOnce(ctx); ran || !errors.Is(err, context.Canceled) {
		t.Errorf("RunOnce: %v %v", ran, err)
	}
	if j := job(t, w.DB, id); j.State != store.JobQueued {
		t.Errorf("job %+v", j)
	}
}

// dropJobs makes every jobs query fail.
func dropJobs(t *testing.T, db *store.DB) {
	t.Helper()
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(context.Background(), `DROP TABLE jobs`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestWorker_QueueErrorsAreLoggedAndRetried: a claim that fails (the
// jobs table is gone) is logged at error and tried again after the poll.
func TestWorker_QueueErrorsAreLoggedAndRetried(t *testing.T) {
	w, logs := newWorker(t, nil)
	dropJobs(t, w.DB)
	w.Poll = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Run(ctx)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(logs.errorRecords(t)) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	errs := logs.errorRecords(t)
	if len(errs) < 2 || !strings.Contains(errs[0]["msg"].(string), "jobs: claiming a job") || errs[0]["task"] != "jobs worker" {
		t.Errorf("records %v", errs)
	}
}

// TestRecover_StaleRunningRequeuedOrFailed (architecture 8.1): jobs a dead
// server left running are queued again, their attempt still counted, when
// attempts remain, and failed with their hook when none do. Queued and
// finished jobs are left alone.
func TestRecover_StaleRunningRequeuedOrFailed(t *testing.T) {
	var calls atomic.Int32
	var causes []string
	handlers := map[string]jobs.Handler{"optimize_media": {
		Run: func(context.Context, jobs.Job) error { return nil }, Failed: recordKV(&calls, &causes), Timeout: time.Minute,
	}}
	db := testkit.New(t).Store

	withAttempts := enqueue(t, db, "optimize_media", "left", 2)
	claim(t, db, 1)
	noneLeft := enqueue(t, db, "optimize_media", "spent", 2)
	claim(t, db, 2)
	unknown := enqueue(t, db, "chromium_check", "", 1)
	claim(t, db, 1)
	queued := enqueue(t, db, "optimize_media", "waiting", 2)

	requeued, failed, err := jobs.Recover(context.Background(), db, now.Add(time.Hour), handlers)
	if err != nil || requeued != 1 || failed != 2 {
		t.Fatalf("jobs.Recover: requeued %d, failed %d, %v", requeued, failed, err)
	}
	if j := job(t, db, withAttempts); j.State != store.JobQueued || j.Attempts != 1 || j.LastError.Valid {
		t.Errorf("job with attempts left: %+v", j)
	}
	stopped := jobs.ErrStoppedWhileRunning.Error()
	if j := job(t, db, noneLeft); j.State != store.JobFailed || j.Attempts != 2 || j.LastError.V != stopped ||
		j.FinishedAt.V != now.Add(time.Hour).Unix() {
		t.Errorf("job with no attempts left: %+v", j)
	}
	if calls.Load() != 1 || causes[0] != stopped {
		t.Errorf("hook calls %d, causes %q", calls.Load(), causes)
	}
	if v, ok := kv(t, db, "failed:spent"); !ok || v != stopped {
		t.Errorf("the hook's write: %q %v", v, ok)
	}
	if j := job(t, db, unknown); j.State != store.JobFailed {
		t.Errorf("job without a handler: %+v", j)
	}
	if j := job(t, db, queued); j.State != store.JobQueued || j.Attempts != 0 {
		t.Errorf("queued job: %+v", j)
	}
	if requeued, failed, err := jobs.Recover(context.Background(), db, now, handlers); requeued+failed != 0 || err != nil {
		t.Errorf("a second jobs.Recover: %d %d %v", requeued, failed, err)
	}
}

// TestRecover_HookFailureStillFails: a failing hook leaves the job failed,
// and its error is returned after every job was tried.
func TestRecover_HookFailureStillFails(t *testing.T) {
	handlers := map[string]jobs.Handler{"optimize_media": {
		Run:     func(context.Context, jobs.Job) error { return nil },
		Failed:  func(context.Context, *store.Tx, jobs.Job, error) error { return errors.New("hook broke") },
		Timeout: time.Minute,
	}}
	db := testkit.New(t).Store
	a := enqueue(t, db, "optimize_media", "", 1)
	claim(t, db, 1)
	b := enqueue(t, db, "optimize_media", "", 1)
	claim(t, db, 1)
	requeued, failed, err := jobs.Recover(context.Background(), db, now, handlers)
	if requeued != 0 || failed != 2 || err == nil || strings.Count(err.Error(), "hook broke") != 2 {
		t.Errorf("jobs.Recover: %d %d %v", requeued, failed, err)
	}
	for _, id := range []int64{a, b} {
		if j := job(t, db, id); j.State != store.JobFailed {
			t.Errorf("job %+v", j)
		}
	}
}

// TestRecover_ReadErrorIsReturned: a jobs table that cannot be read is an
// error.
func TestRecover_ReadErrorIsReturned(t *testing.T) {
	db := testkit.New(t).Store
	dropJobs(t, db)
	if _, _, err := jobs.Recover(context.Background(), db, now, nil); err == nil || !strings.Contains(err.Error(), "jobs: recovering") {
		t.Errorf("jobs.Recover on a closed database: %v", err)
	}
}
