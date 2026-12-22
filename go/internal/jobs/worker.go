package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// Job is the claimed job a handler runs.
type Job struct {
	ID          int64
	Kind        string
	Payload     string
	Attempts    int // including this one
	MaxAttempts int
}

// Handler runs one kind of job.
type Handler struct {
	// Run does the job, outside any transaction, with a context that ends
	// at Timeout or when the worker stops. An error is a failed attempt;
	// Permanent fails the job at once.
	Run func(ctx context.Context, j Job) error
	// Failed, when set, runs in the Write that marks the job failed for
	// good, as a Laravel job's failed() (OptimizeMedia::failed). It must
	// not log at error: the worker reports the failure after the Write.
	Failed func(ctx context.Context, tx *store.Tx, j Job, cause error) error
	// Timeout bounds one attempt (OptimizeMedia's $timeout, 1200 s).
	Timeout time.Duration
}

// permanentError is a failure no retry can fix.
type permanentError struct{ err error }

func (p *permanentError) Error() string { return p.err.Error() }
func (p *permanentError) Unwrap() error { return p.err }

// Permanent marks err as a failure no retry can fix: the worker fails the
// job now, attempts left or not (a missing ffmpeg). Nil stays nil.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err}
}

// isPermanent reports whether Permanent marked err or an error it wraps.
func isPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

// panicError is a handler's recovered panic: a failed attempt.
type panicError struct {
	value any
	stack []byte
}

func (p *panicError) Error() string { return fmt.Sprint("panic: ", p.value) }

// Worker is the one goroutine that runs jobs (architecture 8.1).
type Worker struct {
	DB     *store.DB
	Now    func() time.Time
	Logger *slog.Logger
	// Handlers by job kind. A job of a kind with no handler fails at once.
	Handlers map[string]Handler
	// Poll is how long Run waits for a job when the queue is empty: 1 s
	// when 0.
	Poll time.Duration
	// Wake, when set, ends that wait early: it is nudged after a commit
	// that queued a job.
	Wake <-chan struct{}
	// Paused, when set, is asked before each claim: no job is taken while
	// it says so, as `queue:work` takes none in maintenance mode.
	Paused func() bool
	// settleRetry is the first wait before an outcome the database was too
	// busy to take is written again: 1 s when 0. Each wait doubles, to 30 s.
	settleRetry time.Duration

	// settleTimeout replaces SettleTimeout (tests).
	settleTimeout time.Duration

	mu sync.Mutex
	// held is set from Pause to Resume.
	held bool
	// cancel and idle belong to the attempt under way, and are nil between
	// attempts; idle is closed once its outcome is written.
	cancel context.CancelCauseFunc
	idle   chan struct{}
}

// errPaused is the cause of an attempt's context that Pause cancelled.
var errPaused = errors.New("jobs: the worker was paused")

// defaultPoll is Worker.Poll's default, as `queue:work --sleep` is not
// set and Laravel's worker sleeps 3 s; the shorter wait makes a converted
// upload show sooner, at the cost of one indexed query a second.
const defaultPoll = time.Second

// SettleTimeout bounds the Write that records a job's outcome. It runs
// with the worker's context stripped of its cancel, since a stopping
// server must still record the job it stopped (architecture 8.3 step 3:
// a cancelled context would make BEGIN fail at once).
const SettleTimeout = 5 * time.Second

// errStoppedWhileRunning is last_error of a job a server that died left
// running with no attempts left.
var errStoppedWhileRunning = errors.New("the job was still running when the server stopped, and has no attempts left")

// errNoLongerRunning is an outcome written for a job no longer running:
// with one worker per data folder, a bug.
var errNoLongerRunning = errors.New("it is no longer running")

// Run runs jobs until ctx ends: each ready job in turn, then a wait of Poll
// or until Wake. A job running when ctx ends is stopped through its
// context and put back in the queue with its attempt refunded. Errors of
// the queue itself are logged and retried after Poll.
func (w *Worker) Run(ctx context.Context) {
	poll := w.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	timer := time.NewTimer(poll)
	defer timer.Stop()
	for {
		ran, err := w.RunOnce(ctx)
		if ctx.Err() != nil && (err == nil || errors.Is(err, ctx.Err())) {
			return
		}
		if err != nil {
			w.Logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelError, err.Error(),
				slog.String("task", "jobs worker"), slog.Any("err", err))
		}
		if ran && err == nil {
			continue
		}
		timer.Reset(poll)
		select {
		case <-ctx.Done():
			return
		case <-w.Wake:
		case <-timer.C:
		}
	}
}

// RunOnce claims the oldest ready job, runs it and records the outcome.
// ran is false when no job was ready, or the worker is paused. The error is the queue's (a failed
// claim or a failed record), never the job's own failure, which is logged
// and kept in the row. When ctx ends before a claim, it returns ctx's
// error and runs nothing.
func (w *Worker) RunOnce(ctx context.Context) (ran bool, err error) {
	if err := w.check(); err != nil {
		return false, err
	}
	jobCtx, end, ok := w.begin(ctx)
	if !ok {
		return false, nil
	}
	defer end()
	var claimed store.Job
	err = w.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		claimed, ok, err = store.ClaimJob(ctx, tx, w.Now())
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("jobs: claiming a job: %w", err)
	}
	if !ok {
		return false, nil
	}
	j := fromStore(claimed)
	h, known := w.Handlers[j.Kind]
	var runErr error
	if known {
		runErr = w.call(jobCtx, h, j)
	} else {
		runErr = Permanent(fmt.Errorf("jobs: no handler for job kind %q", j.Kind))
	}
	return true, w.settle(ctx, jobCtx, h, j, runErr)
}

// Pause stops the worker taking jobs until Resume, cancels the one it runs,
// which goes back in the queue with its attempt refunded, and waits until
// that is recorded or ctx ends. Call Resume once per Pause, whatever Pause
// returned.
func (w *Worker) Pause(ctx context.Context) error {
	w.mu.Lock()
	w.held = true
	cancel, idle := w.cancel, w.idle
	w.mu.Unlock()
	if idle == nil {
		return nil
	}
	cancel(errPaused)
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("jobs: waiting for the running job to stop: %w", ctx.Err())
	}
}

// Resume lets the worker take jobs again.
func (w *Worker) Resume() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = false
}

// begin marks an attempt under way, before its claim, so a Pause during the
// claim cancels it too. ok is false while the worker is paused. jobCtx is
// the attempt's context; end marks it over.
func (w *Worker) begin(ctx context.Context) (jobCtx context.Context, end func(), ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.held || (w.Paused != nil && w.Paused()) {
		return nil, nil, false
	}
	jobCtx, cancel := context.WithCancelCause(ctx)
	idle := make(chan struct{})
	w.cancel, w.idle = cancel, idle
	return jobCtx, func() {
		cancel(nil)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.cancel, w.idle = nil, nil
		close(idle)
	}, true
}

// check refuses a worker that cannot run: a missing part or a handler
// without Run or a deadline.
func (w *Worker) check() error {
	if w.DB == nil || w.Now == nil || w.Logger == nil {
		return errors.New("jobs: the worker needs DB, Now and Logger")
	}
	for kind, h := range w.Handlers {
		if h.Run == nil || h.Timeout <= 0 {
			return fmt.Errorf("jobs: the handler of %q needs Run and a Timeout", kind)
		}
	}
	return nil
}

// call runs one attempt with the handler's deadline, a panic recovered
// into an error. A failure past the deadline says so.
func (w *Worker) call(ctx context.Context, h Handler, j Job) (err error) {
	hctx, cancel := context.WithTimeout(ctx, h.Timeout)
	defer cancel()
	defer func() {
		if v := recover(); v != nil {
			err = &panicError{value: v, stack: debug.Stack()}
		}
	}()
	err = h.Run(hctx, j)
	if err != nil && ctx.Err() == nil && errors.Is(hctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("%s job timed out after %v: %w", j.Kind, h.Timeout, err)
	}
	return err
}

// settle records the attempt's outcome: done; queued again with the
// attempt refunded when the worker was stopped or paused; queued again at
// once while attempts remain; else failed, with the handler's hook in the
// same Write. A failed attempt is reported at error first (Laravel's
// Worker::runJob reports the rethrown exception), outside any Write.
func (w *Worker) settle(ctx, jobCtx context.Context, h Handler, j Job, runErr error) error {
	now := w.Now()
	bg := context.WithoutCancel(ctx)
	var record func(context.Context) error
	// hookErr is returned once the job is marked failed without its hook.
	var hookErr error
	outcome := func(what string, fn func(tx *store.Tx) (bool, error)) func(context.Context) error {
		return func(ctx context.Context) error { return w.write(ctx, j, what, fn) }
	}
	switch {
	case runErr == nil:
		record = outcome("finish", func(tx *store.Tx) (bool, error) { return store.FinishJob(tx.Context(), tx, j.ID, now) })
	case ctx.Err() != nil || context.Cause(jobCtx) == errPaused:
		msg := "A job stopped by the shutdown was queued again"
		if ctx.Err() == nil {
			msg = "A job stopped by a pause was queued again"
		}
		w.Logger.LogAttrs(bg, slog.LevelInfo, msg, slog.String("job", j.Kind), slog.Int64("job_id", j.ID))
		record = outcome("requeue", func(tx *store.Tx) (bool, error) { return store.RequeueJob(tx.Context(), tx, j.ID, true) })
	default:
		w.report(bg, j, runErr)
		if !isPermanent(runErr) && j.Attempts < j.MaxAttempts {
			record = outcome("retry", func(tx *store.Tx) (bool, error) {
				return store.RetryJob(tx.Context(), tx, j.ID, runErr.Error(), now)
			})
			break
		}
		record = func(ctx context.Context) error {
			marked, err := failJob(ctx, w.DB, h, j, runErr, now)
			if marked {
				hookErr, err = err, nil
			}
			return err
		}
	}
	if err := w.persist(ctx, record); err != nil {
		return err
	}
	return hookErr
}

// persist writes an outcome, again while the database is too busy to take
// it (`klog search reindex` can hold the write lock longer than that): a job
// left running stays so until the next start. A stop makes one last try.
func (w *Worker) persist(ctx context.Context, record func(context.Context) error) error {
	timeout, wait := w.settleTimeout, w.settleRetry
	if timeout <= 0 {
		timeout = SettleTimeout
	}
	if wait <= 0 {
		wait = time.Second
	}
	for first := true; ; first = false {
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		err := record(wctx)
		cancel()
		if err == nil || ctx.Err() != nil || !(w.DB.IsBusy(err) || errors.Is(err, context.DeadlineExceeded)) {
			return err
		}
		if first {
			w.Logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelWarn, "Recording a job's outcome failed; trying again",
				slog.String("error", err.Error()))
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(2*wait, 30*time.Second)
	}
}

// write runs one outcome statement in its own Write; the job must still
// be running.
func (w *Worker) write(ctx context.Context, j Job, what string, fn func(tx *store.Tx) (bool, error)) error {
	var running bool
	err := w.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		running, err = fn(tx)
		return err
	})
	if err != nil {
		return fmt.Errorf("jobs: %s %s job %d: %w", what, j.Kind, j.ID, err)
	}
	if !running {
		return fmt.Errorf("jobs: %s %s job %d: %w", what, j.Kind, j.ID, errNoLongerRunning)
	}
	return nil
}

// report logs a failed attempt at error: the error's text as the message
// and the error as err, or for a panic its value and stack. An error with a
// LogAttrs method adds those to the record, as an exception's context does.
func (w *Worker) report(ctx context.Context, j Job, runErr error) {
	attrs := []slog.Attr{slog.String("job", j.Kind), slog.Int64("job_id", j.ID), slog.Int("attempt", j.Attempts)}
	var p *panicError
	if errors.As(runErr, &p) {
		attrs = append(attrs, slog.String("stack", string(p.stack)))
	} else {
		attrs = append(attrs, slog.Any("err", runErr))
		var withContext interface{ LogAttrs() []slog.Attr }
		if errors.As(runErr, &withContext) {
			attrs = append(attrs, withContext.LogAttrs()...)
		}
	}
	w.Logger.LogAttrs(ctx, slog.LevelError, runErr.Error(), attrs...)
}

// failJob marks a running job failed with cause as last_error, and runs
// the handler's Failed hook in the same Write. When the hook fails, the
// job is still marked failed, without it, so it is not left running, and
// the hook's error is returned. marked reports whether the job is now
// failed.
func failJob(ctx context.Context, db *store.DB, h Handler, j Job, cause error, now time.Time) (marked bool, err error) {
	mark := func(tx *store.Tx) error {
		running, err := store.FailJob(ctx, tx, j.ID, cause.Error(), now)
		if err == nil && !running {
			err = errNoLongerRunning
		}
		return err
	}
	var hookErr error
	err = db.Write(ctx, func(tx *store.Tx) error {
		if err := mark(tx); err != nil || h.Failed == nil {
			return err
		}
		hookErr = h.Failed(tx.Context(), tx, j, cause)
		return hookErr
	})
	if hookErr == nil {
		if err != nil {
			return false, fmt.Errorf("jobs: fail %s job %d: %w", j.Kind, j.ID, err)
		}
		return true, nil
	}
	hookErr = fmt.Errorf("jobs: the failure hook of %s job %d: %w", j.Kind, j.ID, hookErr)
	if err := db.Write(ctx, mark); err != nil {
		return false, errors.Join(hookErr, fmt.Errorf("jobs: fail %s job %d: %w", j.Kind, j.ID, err))
	}
	return true, hookErr
}

func fromStore(j store.Job) Job {
	return Job{ID: j.ID, Kind: j.Kind, Payload: j.Payload, Attempts: j.Attempts, MaxAttempts: j.MaxAttempts}
}

// Recover settles the jobs a server that died left running (architecture
// 8.1), at start, before the worker runs: no worker runs them, since the
// caller holds data/klog.lock. A job with attempts left is queued again,
// its attempt still counted; one with none is failed with its kind's
// hook. A hook's failure still fails the job, and is returned with the
// others after every job was tried.
func Recover(ctx context.Context, db *store.DB, now time.Time, handlers map[string]Handler) (requeued, failed int, err error) {
	stale, err := store.StaleRunningJobs(ctx, db.Read())
	if err != nil {
		return 0, 0, fmt.Errorf("jobs: recovering: %w", err)
	}
	var errs []error
	for _, s := range stale {
		j := fromStore(s)
		if j.Attempts < j.MaxAttempts {
			var running bool
			err := db.Write(ctx, func(tx *store.Tx) error {
				var err error
				running, err = store.RequeueJob(ctx, tx, j.ID, false)
				return err
			})
			if err != nil {
				errs = append(errs, fmt.Errorf("jobs: requeue %s job %d: %w", j.Kind, j.ID, err))
			} else if running {
				requeued++
			}
			continue
		}
		marked, err := failJob(ctx, db, handlers[j.Kind], j, errStoppedWhileRunning, now)
		if marked {
			failed++
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return requeued, failed, errors.Join(errs...)
}
