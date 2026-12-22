package app

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/diegovogel/klog/internal/jobs"
)

// Handler is the web server Serve runs: *web.Server, which app may not
// import (architecture 1). Shutdown waits for the requests ServeHTTP
// started, until ctx ends.
type Handler interface {
	http.Handler
	// HTTPServer is the net/http server for addr with the web layer's
	// limits (architecture 2.5), serving the handler itself.
	HTTPServer(addr string) *http.Server
	Shutdown(ctx context.Context) error
}

// ServeOptions are what Serve runs and its shutdown deadlines
// (architecture 8.3). A zero deadline takes its default.
type ServeOptions struct {
	// Listener is bound by the caller, so a taken port fails before
	// anything in the data folder changes.
	Listener net.Listener
	Handler  Handler
	// Ready, when set, is called once the start steps are done, just
	// before HTTP starts accepting (the readiness line).
	Ready func()
	// Grace is how long running requests may finish after the stop (20 s);
	// Cut how long they are waited on after their connections are closed
	// and their contexts cancelled (5 s).
	Grace, Cut time.Duration
	// WorkerStop is how long the stopped worker may take to put its job
	// back (5 s); RemovalsDrain how long deferred removals are drained
	// (5 s).
	WorkerStop, RemovalsDrain time.Duration
}

// Default shutdown deadlines (architecture 8.3).
const (
	DefaultGrace         = 20 * time.Second
	DefaultCut           = 5 * time.Second
	DefaultWorkerStop    = 5 * time.Second
	DefaultRemovalsDrain = 5 * time.Second
)

// serveStep, when set, is called as Serve reaches each start step:
// "sweep", "reset" (demo mode), "recover", "worker", "scheduler", "http"
// (tests).
var serveStep func(step string)

// tuneScheduler, when set, changes the scheduler before Serve starts it
// (tests).
var tuneScheduler func(*jobs.Scheduler)

func (o *ServeOptions) defaults() {
	for _, d := range []struct {
		v   *time.Duration
		def time.Duration
	}{{&o.Grace, DefaultGrace}, {&o.Cut, DefaultCut}, {&o.WorkerStop, DefaultWorkerStop}, {&o.RemovalsDrain, DefaultRemovalsDrain}} {
		if *d.v <= 0 {
			*d.v = d.def
		}
	}
}

// Serve runs the server until ctx ends (architecture 9.1, 8.3), and closes
// the app when it returns, whatever happens. The caller has built the app
// with its locks (klog.lock and tmp/<pid>/) and bound the listener.
//
// Start: sweep the work folders of gone processes (9.2), reset the demo in
// demo mode (15), settle the jobs a dead server left running (8.1), start the
// job worker, the scheduler and the deferred removals, then HTTP. Stop, in 8.3's order: HTTP (no new
// connections, Grace for running requests, then their connections and
// contexts cut and Cut more), then the scheduler and the worker together
// (the running task is cancelled; the running job is stopped and queued
// again with the attempt refunded; WorkerStop at most for both), then the
// deferred removals (RemovalsDrain at most), and last the database and the
// locks: checkpointed and closed when nothing runs, else closed without the
// checkpoint (CloseRunning).
func (a *App) Serve(ctx context.Context, o ServeOptions) error {
	if o.Listener == nil || o.Handler == nil {
		return errors.Join(errors.New("app: Serve needs a Listener and a Handler"), a.Close(context.Background()))
	}
	o.defaults()
	scheduler, err := a.Scheduler()
	if err != nil {
		return errors.Join(err, o.Listener.Close(), a.Close(context.Background()))
	}
	if tuneScheduler != nil {
		tuneScheduler(scheduler)
	}
	step := func(name string) {
		if serveStep != nil {
			serveStep(name)
		}
	}
	bg := context.WithoutCancel(ctx)

	step("sweep")
	a.sweep()

	if a.Demo.On() {
		// The demo server's deploy restarts Klog, which stands for the reset
		// its deploy script runs. A failed one serves the maintenance page.
		step("reset")
		if err := a.ResetDemo(ctx, ResetOptions{Automatic: true}); err != nil && ctx.Err() == nil {
			a.Logger.LogAttrs(bg, slog.LevelError, err.Error(), slog.String("task", "demo reset"), slog.Any("err", err))
		}
	}

	if a.InMaintenance() {
		a.Logger.Warn("Klog is starting in maintenance mode, and every page says so. End it with klog maintenance off")
	}

	step("recover")
	requeued, failed, err := jobs.Recover(bg, a.Store, a.Clock.Now(), a.JobHandlers)
	if requeued+failed > 0 {
		a.Logger.Warn("Jobs left running by a stopped server were settled", "requeued", requeued, "failed", failed)
	}
	if err != nil {
		a.Logger.LogAttrs(bg, slog.LevelError, err.Error(), slog.String("task", "jobs recovery"), slog.Any("err", err))
	}

	step("worker")
	workerCtx, stopWorker := context.WithCancel(bg)
	defer stopWorker()
	workerDone := make(chan struct{})
	// Set before the scheduler starts, whose reset pauses it.
	a.worker = a.Worker()
	go func() {
		defer close(workerDone)
		a.worker.Run(workerCtx)
	}()
	step("scheduler")
	schedulerCtx, stopScheduler := context.WithCancel(bg)
	defer stopScheduler()
	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		if schedulerOn {
			scheduler.Run(schedulerCtx)
		}
	}()
	removalsCtx, stopRemovals := context.WithCancel(bg)
	defer stopRemovals()
	removalsDone := make(chan struct{})
	go func() {
		defer close(removalsDone)
		a.Removals.Run(removalsCtx)
	}()

	step("http")
	base, cancelBase := context.WithCancel(bg)
	defer cancelBase()
	hs := o.Handler.HTTPServer(o.Listener.Addr().String())
	hs.BaseContext = func(net.Listener) context.Context { return base }
	if o.Ready != nil {
		o.Ready()
	}
	done := make(chan error, 1)
	go func() { done <- hs.Serve(o.Listener) }()
	running, left := false, false
	select {
	case err = <-done:
	case <-ctx.Done():
		running = shutdownHTTP(hs, o, cancelBase)
		if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
			err = serveErr
		}
	}
	if err != nil {
		// Logged here: the close below is the last chance to mail it.
		a.Logger.LogAttrs(bg, slog.LevelError, err.Error(), slog.String("task", "serve"), slog.Any("err", err))
	}

	// Both are cancelled before either is waited on, and share one wait, so
	// the stop stays inside the supervisor's time.
	stopScheduler()
	stopWorker()
	wait, cancelWait := context.WithTimeout(bg, o.WorkerStop)
	defer cancelWait()
	if !ended(wait, schedulerDone) {
		a.Logger.Warn("A scheduled task did not stop in time", "waited", o.WorkerStop.String())
		left = true
	}
	if !ended(wait, workerDone) {
		a.Logger.Warn("The job worker did not stop in time; its job is settled at the next start",
			"waited", o.WorkerStop.String())
		left = true
	}
	stopRemovals()
	<-removalsDone
	a.drainRemovals(o.RemovalsDrain)

	// Says why the close below may take a while.
	if n := a.errMail.Pending(); n > 0 {
		a.Logger.Info("Sending the remaining error mail", "records", n)
	}
	var closeErr error
	if running || left {
		if running {
			a.Logger.Warn("requests were still running at shutdown; the WAL is left for the next open")
		}
		closeErr = a.CloseRunning()
	} else {
		closeErr = a.Close(context.Background())
	}
	if err == nil {
		err = closeErr
	}
	return err
}

// sweep removes the work folders of gone processes, and logs what did not
// go well.
func (a *App) sweep() {
	swept := a.SweepTmp()
	for _, err := range swept.Errors {
		a.Logger.Warn("A work folder under tmp/ could not be swept", "error", err.Error())
	}
	if swept.Killed > 0 {
		a.Logger.Warn("Programs a stopped process left running were stopped", "count", swept.Killed)
	}
}

// ended reports whether done is closed before ctx ends.
func ended(ctx context.Context, done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-ctx.Done():
	}
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// shutdownHTTP stops the HTTP server in the order of architecture 8.3 step
// 2: no new connections, then up to Grace for running requests; past that
// the connections are closed, the requests' context cancelled, and the
// in-flight group waited on for Cut more. It reports whether requests were
// still running at the end.
func shutdownHTTP(hs *http.Server, o ServeOptions, cancelBase context.CancelFunc) bool {
	grace, cancel := context.WithTimeout(context.Background(), o.Grace)
	defer cancel()
	if hs.Shutdown(grace) != nil {
		_ = hs.Close()
		cancelBase()
	}
	cut, cancelCut := context.WithTimeout(context.Background(), o.Cut)
	defer cancelCut()
	return o.Handler.Shutdown(cut) != nil
}

// drainRemovals removes the deferred removals before the app closes, for
// up to d (architecture 8.3 step 3); what is left is logged and lost (the
// files are extras no row names, and the upload cleanup sweeps chunk
// folders).
func (a *App) drainRemovals(d time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := a.Removals.Drain(ctx); err != nil {
		a.Logger.Warn("Deferred file removals were not done before the stop",
			"names", a.Removals.Pending(), "error", err.Error())
	}
}

// Worker is the job worker over the app's database, clock, logger and
// JobHandlers, woken by WakeJobs when a commit queued a job (else it looks
// again after the worker's default poll). It takes no job in maintenance
// mode.
func (a *App) Worker() *jobs.Worker {
	return &jobs.Worker{
		DB: a.Store, Now: a.Clock.Now, Logger: a.Logger, Handlers: a.JobHandlers, Wake: a.wake,
		Paused: a.InMaintenance,
	}
}

// WakeJobs nudges the worker to look for a job now, without waiting: web
// calls it after a commit that queued one. A nudge already pending
// covers this one.
func (a *App) WakeJobs() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}
