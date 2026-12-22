package app

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/cron"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
)

// fakeHandler stands in for *web.Server: it counts the requests it runs,
// and Shutdown waits for them.
type fakeHandler struct {
	inflight atomic.Int32
	serve    func(w http.ResponseWriter, r *http.Request)
}

func (f *fakeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.inflight.Add(1)
	defer f.inflight.Add(-1)
	if f.serve != nil {
		f.serve(w, r)
		return
	}
	_, _ = io.WriteString(w, "ok")
}

func (f *fakeHandler) HTTPServer(addr string) *http.Server {
	return &http.Server{Addr: addr, Handler: f}
}

func (f *fakeHandler) Shutdown(ctx context.Context) error {
	for f.inflight.Load() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil
}

// syncLog is a log sink safe for the server's goroutines.
type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// serveApp is a server's app (both locks) logging to the returned sink.
// Serve closes it; a test that never serves closes it at the end.
func serveApp(t *testing.T) (*App, *syncLog) {
	t.Helper()
	log := &syncLog{}
	a, err := New(context.Background(), testConfig(t), Options{Migrate: true, Lock: true, Tmp: true, LogOut: log})
	if err != nil {
		t.Fatal(err)
	}
	return a, log
}

// serving is a Serve running in the background.
type serving struct {
	addr  string
	ready chan struct{}
	done  chan error
	stop  context.CancelFunc
}

func startServing(t *testing.T, a *App, o ServeOptions) *serving {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &serving{addr: ln.Addr().String(), ready: make(chan struct{}), done: make(chan error, 1), stop: cancel}
	o.Listener = ln
	if o.Handler == nil {
		o.Handler = &fakeHandler{}
	}
	ready := o.Ready
	o.Ready = func() {
		if ready != nil {
			ready()
		}
		close(s.ready)
	}
	go func() { s.done <- a.Serve(ctx, o) }()
	select {
	case <-s.ready:
	case err := <-s.done:
		t.Fatalf("Serve returned before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not get ready")
	}
	return s
}

// wait stops nothing: it waits for Serve to return.
func (s *serving) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("Serve did not return")
		return nil
	}
}

func enqueueJob(t *testing.T, a *App, kind string, maxAttempts int) int64 {
	t.Helper()
	var id int64
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		if err := store.EnqueueJob(context.Background(), tx, kind, "{}", maxAttempts, a.Clock.Now()); err != nil {
			return err
		}
		return tx.QueryRowContext(context.Background(), `SELECT max(id) FROM jobs`).Scan(&id)
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func readJob(t *testing.T, db *store.DB, id int64) store.Job {
	t.Helper()
	j, ok, err := store.JobByID(context.Background(), db.Read(), id)
	if err != nil || !ok {
		t.Fatalf("job %d: %v %v", id, err, ok)
	}
	return j
}

// reopen opens the stopped app's database again.
func reopen(t *testing.T, a *App) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), a.Config.DatabasePath(), a.Store.Driver(), store.Options{Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestServe_StartOrder (architecture 9.1, 8.1): the work folders of gone
// processes are swept, then the jobs a dead server left running are
// settled, then the worker and the scheduler start, then HTTP; the
// readiness call comes last. The settled job then runs in the worker, and the stop releases
// both locks and removes the work folder.
func TestServe_StartOrder(t *testing.T) {
	a, log := serveApp(t)
	root := dataRoot(t, a.Config.DataDir)
	leave(t, root, "tmp/999999")
	if err := root.WriteFile("tmp/999999/"+ownerLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stale := enqueueJob(t, a, "probe", 2)
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, _, err := store.ClaimJob(context.Background(), tx, a.Clock.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ran := make(chan jobs.Job, 1)
	a.JobHandlers["probe"] = jobs.Handler{
		Run:     func(_ context.Context, j jobs.Job) error { ran <- j; return nil },
		Timeout: time.Minute,
	}

	var steps []string
	serveStep = func(step string) {
		steps = append(steps, step)
		switch step {
		case "recover":
			if _, err := root.Stat("tmp/999999"); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("recovery started before the sweep removed the orphan: %v", err)
			}
		case "worker":
			if j := readJob(t, a.Store, stale); j.State != store.JobQueued || j.Attempts != 1 {
				t.Errorf("the worker started before the stale job was settled: %+v", j)
			}
		}
	}
	defer func() { serveStep = nil }()

	s := startServing(t, a, ServeOptions{Ready: func() { steps = append(steps, "ready") }})
	if want := []string{"sweep", "recover", "worker", "scheduler", "http", "ready"}; !slices.Equal(steps, want) {
		t.Errorf("steps %q, want %q", steps, want)
	}
	resp, err := http.Get("http://" + s.addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok" {
		t.Errorf("body %q", body)
	}
	select {
	case j := <-ran:
		if j.ID != stale || j.Attempts != 2 {
			t.Errorf("ran %+v", j)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the worker did not run the requeued job")
	}
	if !strings.Contains(log.String(), `"msg":"Jobs left running by a stopped server were settled","requeued":1,"failed":0`) {
		t.Errorf("the recovery was not logged: %s", log.String())
	}

	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if j := readJob(t, reopen(t, a), stale); j.State != store.JobDone {
		t.Errorf("job %+v", j)
	}
	if _, err := root.Stat(a.Tmp); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the work folder is left: %v", err)
	}
	if lockedByOther(t, root, config.LockName) {
		t.Error("the data folder's lock is still held after Serve returned")
	}
	if strings.Contains(log.String(), `"level":"ERROR"`) {
		t.Errorf("errors logged: %s", log.String())
	}
}

// TestServe_StopRequeuesTheRunningJob (architecture 8.3 step 3): a job
// running at the stop is stopped through its context and queued again with
// its attempt refunded, and the database is closed with its checkpoint.
func TestServe_StopRequeuesTheRunningJob(t *testing.T) {
	a, log := serveApp(t)
	started := make(chan struct{})
	a.JobHandlers["probe"] = jobs.Handler{
		Run: func(ctx context.Context, _ jobs.Job) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		Timeout: time.Hour,
	}
	id := enqueueJob(t, a, "probe", 2)
	s := startServing(t, a, ServeOptions{})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not start")
	}
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if j := readJob(t, reopen(t, a), id); j.State != store.JobQueued || j.Attempts != 0 || j.LastError.Valid {
		t.Errorf("job %+v", j)
	}
	if strings.Contains(log.String(), `"level":"ERROR"`) || strings.Contains(log.String(), "WAL is left") {
		t.Errorf("log: %s", log.String())
	}
}

// TestServe_WorkerThatDoesNotStopIsLeft: a handler that ignores its
// context holds the stop for WorkerStop only; the database is then closed
// without the checkpoint, and the job stays running for the next start's
// recovery.
func TestServe_WorkerThatDoesNotStopIsLeft(t *testing.T) {
	a, log := serveApp(t)
	started, release := make(chan struct{}), make(chan struct{})
	a.JobHandlers["probe"] = jobs.Handler{
		Run: func(context.Context, jobs.Job) error {
			close(started)
			<-release
			return nil
		},
		Timeout: time.Hour,
	}
	id := enqueueJob(t, a, "probe", 2)
	s := startServing(t, a, ServeOptions{WorkerStop: 100 * time.Millisecond})
	<-started
	begin := time.Now()
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if took := time.Since(begin); took < 100*time.Millisecond || took > 5*time.Second {
		t.Errorf("the stop took %v", took)
	}
	if !strings.Contains(log.String(), "The job worker did not stop in time") {
		t.Errorf("log: %s", log.String())
	}
	// CloseRunning, not Close: the work folder, where the stuck job's
	// tools may still write, is left for the next start's sweep.
	if _, err := dataRoot(t, a.Config.DataDir).Stat(a.Tmp); err != nil {
		t.Errorf("the work folder: %v", err)
	}
	if j := readJob(t, reopen(t, a), id); j.State != store.JobRunning {
		t.Errorf("job %+v", j)
	}
	close(release)
	// The worker then finds the database closed and says so.
	waitFor(t, "the worker's last report", func() bool { return strings.Contains(log.String(), "finish probe job") })
}

// everyMinute gives the server's scheduler one task, run, due at once: the
// first sleep ends by itself and moves the clock to the next minute.
func everyMinute(t *testing.T, run func(context.Context) error) {
	t.Helper()
	if !schedulerOn {
		t.Skip("the klogparity build starts no scheduler")
	}
	schedule, err := cron.Parse("* * * * *")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	slept := false
	tuneScheduler = func(s *jobs.Scheduler) {
		s.Tasks = []jobs.Task{{Name: "probe", Schedule: schedule, Run: run}}
		s.Now = func() time.Time { return now }
		s.Sleep = func(ctx context.Context, d time.Duration) error {
			if !slept {
				slept = true
				now = now.Add(d)
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		}
	}
	t.Cleanup(func() { tuneScheduler = nil })
}

// TestServe_StopCancelsTheRunningTask: what a cancelled task returns is not
// an error to mail, and the stop is clean.
func TestServe_StopCancelsTheRunningTask(t *testing.T) {
	a, log := serveApp(t)
	started := make(chan struct{})
	everyMinute(t, func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return errors.New("interrupted (9)")
	})
	s := startServing(t, a, ServeOptions{})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the task did not start")
	}
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if strings.Contains(log.String(), `"level":"ERROR"`) || strings.Contains(log.String(), "did not stop") {
		t.Errorf("log: %s", log.String())
	}
}

// TestServe_TaskThatDoesNotStopIsLeft: like a job's handler, a task that
// ignores its context holds the stop for WorkerStop only, and the database
// is closed without the checkpoint.
func TestServe_TaskThatDoesNotStopIsLeft(t *testing.T) {
	a, log := serveApp(t)
	started, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	everyMinute(t, func(context.Context) error {
		defer close(ended)
		close(started)
		<-release
		return nil
	})
	s := startServing(t, a, ServeOptions{WorkerStop: 100 * time.Millisecond})
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the task did not start")
	}
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if !strings.Contains(log.String(), "A scheduled task did not stop in time") ||
		strings.Contains(log.String(), "The job worker did not stop") {
		t.Errorf("log: %s", log.String())
	}
	if _, err := dataRoot(t, a.Config.DataDir).Stat(a.Tmp); err != nil {
		t.Errorf("the work folder: %v", err)
	}
	close(release)
	<-ended
}

// TestServe_RemovalsDeferredWhileServingThenDrainedAtStop (G2's wiring,
// architecture 4.6 and 8.3 step 3): while a media backup holds the
// removals lock, a removal is deferred and done by the background drain
// once the lock is free; at the stop, what is still deferred is waited on
// for RemovalsDrain only, then logged by name.
func TestServe_RemovalsDeferredWhileServingThenDrainedAtStop(t *testing.T) {
	a, log := serveApp(t)
	backup := dataRoot(t, a.Config.DataDir)
	hold := func() func() {
		release, err := config.Flock(context.Background(), backup, config.FileRemovalsLock, false, config.LockRetry)
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	for _, name := range []string{"media/early.jpg", "media/late.jpg"} {
		if err := backup.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := startServing(t, a, ServeOptions{RemovalsDrain: 200 * time.Millisecond})

	release := hold()
	if err := a.Removals.Remove(a.Data, "media/early.jpg"); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Stat("media/early.jpg"); err != nil {
		t.Fatalf("removed while the backup held the lock: %v", err)
	}
	release()
	waitFor(t, "the deferred removal", func() bool {
		_, err := backup.Stat("media/early.jpg")
		return errors.Is(err, fs.ErrNotExist)
	})

	release = hold()
	defer release()
	if err := a.Removals.Remove(a.Data, "media/late.jpg"); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if took := time.Since(begin); took < 200*time.Millisecond || took > 5*time.Second {
		t.Errorf("the stop took %v, want the 200ms drain", took)
	}
	if !strings.Contains(log.String(), `"msg":"Deferred file removals were not done before the stop","names":["media/late.jpg"]`) {
		t.Errorf("log: %s", log.String())
	}
	if _, err := backup.Stat("media/late.jpg"); err != nil {
		t.Errorf("the undrained file: %v", err)
	}
}

// TestServe_ListenerErrorClosesTheApp: an HTTP server that cannot serve
// ends Serve with its error, and the app is closed all the same.
func TestServe_ListenerErrorClosesTheApp(t *testing.T) {
	a, _ := serveApp(t)
	root := dataRoot(t, a.Config.DataDir)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if err := a.Serve(context.Background(), ServeOptions{Listener: ln, Handler: &fakeHandler{}}); err == nil {
		t.Fatal("Serve on a closed listener returned nil")
	}
	if lockedByOther(t, root, config.LockName) {
		t.Error("the data folder's lock is still held")
	}

	a, _ = serveApp(t)
	root = dataRoot(t, a.Config.DataDir)
	if err := a.Serve(context.Background(), ServeOptions{Handler: &fakeHandler{}}); err == nil || !strings.Contains(err.Error(), "needs a Listener") {
		t.Errorf("Serve without a listener: %v", err)
	}
	if lockedByOther(t, root, config.LockName) {
		t.Error("the data folder's lock is still held after the refusal")
	}
}

// TestServe_ShutdownCutsALongRequest (architecture 8.3 step 2): a request
// still running after Grace is cut, waited on for Cut, and the database
// is then closed without the checkpoint when it still runs.
func TestServe_ShutdownCutsALongRequest(t *testing.T) {
	a, log := serveApp(t)
	entered, release := make(chan struct{}), make(chan struct{})
	h := &fakeHandler{serve: func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
	}}
	s := startServing(t, a, ServeOptions{Handler: h, Grace: 50 * time.Millisecond, Cut: 50 * time.Millisecond})
	go func() {
		if resp, err := http.Get("http://" + s.addr + "/"); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	close(release)
	if !strings.Contains(log.String(), "requests were still running at shutdown") {
		t.Errorf("log: %s", log.String())
	}
}

// TestWakeJobs_KeepsOneNudge: a nudge never blocks, and nudges while one
// is pending are one.
func TestWakeJobs_KeepsOneNudge(t *testing.T) {
	a, _ := serveApp(t)
	defer a.Close(context.Background())
	a.WakeJobs()
	a.WakeJobs()
	if len(a.wake) != 1 {
		t.Errorf("%d nudges pending", len(a.wake))
	}
	w := a.Worker()
	if w.DB != a.Store || w.Wake == nil || w.Handlers == nil {
		t.Errorf("worker %+v", w)
	}
}

// The server's worker takes no job in maintenance mode, as queue:work.
func TestServe_WorkerTakesNoJobInMaintenance(t *testing.T) {
	a, _ := serveApp(t)
	defer a.Close(context.Background())
	a.JobHandlers["probe"] = jobs.Handler{Run: func(context.Context, jobs.Job) error { return nil }, Timeout: time.Minute}
	enqueueJob(t, a, "probe", 1)
	w := a.Worker()
	for _, down := range []bool{true, false} {
		if err := config.SetMaintenance(a.Data, down); err != nil {
			t.Fatal(err)
		}
		if ran, err := w.RunOnce(context.Background()); ran == down || err != nil {
			t.Errorf("in maintenance %v: ran %v, %v", down, ran, err)
		}
	}
}

// A marker left behind answers every page with a 503, so the log says why.
func TestServe_SaysItStartsInMaintenanceMode(t *testing.T) {
	for _, down := range []bool{true, false} {
		a, log := serveApp(t)
		if err := config.SetMaintenance(a.Data, down); err != nil {
			t.Fatal(err)
		}
		startServing(t, a, ServeOptions{}).stop()
		if got := strings.Contains(log.String(), "starting in maintenance mode"); got != down {
			t.Errorf("maintenance %v: said so %v", down, got)
		}
	}
}

// The daily housekeeping also sweeps what a killed command left under tmp/.
func TestServe_HousekeepingSweepsGoneProcessesFolders(t *testing.T) {
	a, _ := serveApp(t)
	defer a.Close(context.Background())
	root := dataRoot(t, a.Config.DataDir)
	leave(t, root, "tmp/999999")
	if err := root.WriteFile("tmp/999999/"+ownerLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Housekeep(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat("tmp/999999"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder is left: %v", err)
	}
	if _, err := root.Stat(a.Tmp); err != nil {
		t.Errorf("the server's own folder: %v", err)
	}
}
