package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/store"
)

// demoApp is a demo server's app (both locks) logging to the returned sink.
func demoApp(t *testing.T, env ...string) (*App, *syncLog) {
	t.Helper()
	log := &syncLog{}
	a, err := New(context.Background(), testConfig(t, append([]string{"KLOG_DEMO=true"}, env...)...),
		Options{Migrate: true, Lock: true, Tmp: true, LogOut: log, BcryptCost: 4})
	if err != nil {
		t.Fatal(err)
	}
	// Serve closes it too; a second close does nothing.
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a, log
}

func resetNow(t *testing.T, a *App) {
	t.Helper()
	if err := a.ResetDemo(context.Background(), ResetOptions{}); err != nil {
		t.Fatal(err)
	}
}

// rowsOf is every row of a one-column query.
func rowsOf(t *testing.T, db *store.DB, query string) (out []string) {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

const (
	accountsSQL = `SELECT email FROM users ORDER BY id`
	idsSQL      = `SELECT 'u' || id FROM users UNION ALL SELECT 'c' || id FROM children
UNION ALL SELECT 'm' || id FROM memories UNION ALL SELECT 'f' || id FROM media UNION ALL SELECT 't' || id FROM tags
ORDER BY 1`
)

func execute(t *testing.T, a *App, query string) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// failSeeding makes the seed's transaction fail, and returns the repair.
func failSeeding(t *testing.T, a *App) (repair func()) {
	t.Helper()
	execute(t, a, `CREATE TRIGGER no_children BEFORE INSERT ON children BEGIN SELECT RAISE(ABORT, 'boom'); END`)
	return func() { execute(t, a, `DROP TRIGGER no_children`) }
}

// writeMedia puts a file under the data folder and returns whether it is
// still there.
func writeMedia(t *testing.T, a *App, name string) (there func() bool) {
	t.Helper()
	if err := a.Data.MkdirAll(name[:strings.LastIndexByte(name, '/')], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.WriteFile(name, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() bool {
		_, err := a.Data.Stat(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	}
}

func TestServe_DemoResetSeedsBeforeReady(t *testing.T) {
	a, log := demoApp(t)
	var steps []string
	serveStep = func(step string) { steps = append(steps, step) }
	defer func() { serveStep = nil }()
	var atReady []string
	s := startServing(t, a, ServeOptions{Ready: func() {
		atReady = append(rowsOf(t, a.Store, accountsSQL), rowsOf(t, a.Store, `SELECT count(*) FROM memories`)...)
	}})
	if want := []string{"sweep", "reset", "recover", "worker", "scheduler", "http"}; !slices.Equal(steps, want) {
		t.Errorf("steps %q, want %q", steps, want)
	}
	if want := []string{"demo@example.com", "alex@example.com", "29"}; !slices.Equal(atReady, want) {
		t.Errorf("at ready %q, want %q", atReady, want)
	}
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if !strings.Contains(log.String(), `"msg":"`+DemoResetMsg+`"`) {
		t.Errorf("the reset was not logged: %s", log.String())
	}
}

// D24: a failed reset leaves the maintenance page up, and the server serves.
func TestServe_FailedDemoResetStillServes(t *testing.T) {
	a, log := demoApp(t)
	failSeeding(t, a)
	s := startServing(t, a, ServeOptions{})
	if !a.InMaintenance() {
		t.Error("maintenance mode is off after a failed reset")
	}
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if got := log.String(); !strings.Contains(got, `"level":"ERROR"`) || !strings.Contains(got, "demo reset aborted at: Seeding demo content… ") ||
		!strings.Contains(got, "boom. Leaving the app in maintenance mode.") {
		t.Errorf("log %s", got)
	}
}

func TestDemo_ResetRefusedOutsideDemoMode(t *testing.T) {
	a, _ := serveApp(t)
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	execute(t, a, `INSERT INTO users (name, email, password) VALUES ('n', 'demo@example.com', 'p')`)
	there := writeMedia(t, a, "media/uploads/kept.jpg")
	for _, o := range []ResetOptions{{}, {Automatic: true}} {
		if err := a.ResetDemo(context.Background(), o); !errors.Is(err, ErrNotDemo) {
			t.Errorf("%+v: %v", o, err)
		}
	}
	if got := rowsOf(t, a.Store, accountsSQL); len(got) != 1 || !there() || a.InMaintenance() {
		t.Errorf("accounts %q, file %v", got, there())
	}
}

func TestDemo_ResetGivesSameIDsAndKeepsNoOldFile(t *testing.T) {
	a, _ := demoApp(t)
	resetNow(t, a)
	first := rowsOf(t, a.Store, idsSQL)
	execute(t, a, `INSERT INTO users (name, email, password) VALUES ('visitor', 'v@example.test', 'p')`)
	execute(t, a, `INSERT INTO kv (key, value) VALUES ('k', 'v')`)
	upload := writeMedia(t, a, "media/uploads/2020/01/visitor.jpg")
	chunk := writeMedia(t, a, "chunks/some-upload/0.part")
	var steps []string
	if err := a.ResetDemo(context.Background(), ResetOptions{Step: func(s string) { steps = append(steps, s) }}); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, a.Store, idsSQL); !slices.Equal(got, first) {
		t.Errorf("ids %q, first %q", got, first)
	}
	if got := rowsOf(t, a.Store, `SELECT key FROM kv`); len(got) != 0 {
		t.Errorf("kv %q", got)
	}
	if upload() || chunk() {
		t.Error("a visitor's file survived")
	}
	var files []string
	for _, dir := range []string{"media", "chunks"} {
		if err := fs.WalkDir(a.Data.FS(), dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				files = append(files, p)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) != 14 {
		t.Errorf("%d files after the reset: %q", len(files), files)
	}
	want := []string{"Application is now in maintenance mode.", "Clearing demo media…", "Rebuilding database…",
		"Evicting stale sessions…", "Seeding demo content…", "Rebuilding search index…", "Application is now live."}
	if !slices.Equal(steps, want) {
		t.Errorf("steps %q", steps)
	}
	if a.InMaintenance() {
		t.Error("maintenance mode is still on")
	}
}

func TestDemo_FailedResetKeepsTheOldRowsAndALaterOneClearsIt(t *testing.T) {
	a, _ := demoApp(t)
	resetNow(t, a)
	before := rowsOf(t, a.Store, idsSQL)
	repair := failSeeding(t, a)
	if err := a.ResetDemo(context.Background(), ResetOptions{}); err == nil {
		t.Fatal("the reset did not fail")
	}
	// The wipe and the seed are one transaction.
	if got := rowsOf(t, a.Store, idsSQL); !slices.Equal(got, before) {
		t.Errorf("rows %q, before %q", got, before)
	}
	if !a.InMaintenance() {
		t.Error("maintenance mode is off")
	}
	repair()
	resetNow(t, a)
	if a.InMaintenance() {
		t.Error("maintenance mode is still on")
	}
}

// holdBackup takes the file-removals lock as `klog backup --media` does.
func holdBackup(t *testing.T, a *App) (release func()) {
	t.Helper()
	release, err := config.Flock(context.Background(), a.Data, config.FileRemovalsLock, false, config.LockRetry)
	if err != nil {
		t.Fatal(err)
	}
	return release
}

func TestDemo_ResetWaitsForABackupWithoutMaintenance(t *testing.T) {
	a, _ := demoApp(t)
	there := writeMedia(t, a, "media/uploads/kept.jpg")
	release := holdBackup(t, a)
	done := make(chan error, 1)
	go func() { done <- a.ResetDemo(context.Background(), ResetOptions{}) }()
	// The second reset is refused while the first waits.
	waitFor(t, "the first reset to start", func() bool {
		if a.resetMu.TryLock() {
			a.resetMu.Unlock()
			return false
		}
		return true
	})
	if err := a.ResetDemo(context.Background(), ResetOptions{}); !errors.Is(err, ErrResetRunning) {
		t.Errorf("a second reset: %v", err)
	}
	select {
	case err := <-done:
		t.Fatalf("the reset did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if a.InMaintenance() || !there() {
		t.Error("the reset closed or deleted before it had the lock")
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if there() {
		t.Error("the file survived")
	}
}

// A request that is writing finishes before anything is deleted.
func TestDemo_ResetWaitsForTheRunningWrites(t *testing.T) {
	a, _ := demoApp(t)
	there := writeMedia(t, a, "media/uploads/kept.jpg")
	arrived := a.Gate.Generation()
	leave, ok := a.Gate.Enter(arrived)
	if !ok {
		t.Fatal("the gate is closed")
	}
	done := make(chan error, 1)
	go func() { done <- a.ResetDemo(context.Background(), ResetOptions{}) }()
	waitFor(t, "the gate to close", func() bool { return a.Gate.Generation() != arrived })
	time.Sleep(100 * time.Millisecond)
	if a.InMaintenance() || !there() {
		t.Error("the reset did not wait for the write")
	}
	leave()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if leave, ok := a.Gate.Enter(a.Gate.Generation()); !ok {
		t.Error("the gate stayed closed")
	} else {
		leave()
	}
}

func TestDemo_ResetStopsTheRunningJobAndLetsTheWorkerGoOn(t *testing.T) {
	a, _ := demoApp(t)
	started := make(chan struct{})
	a.JobHandlers["probe"] = jobs.Handler{
		Run: func(ctx context.Context, _ jobs.Job) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
		Timeout: time.Minute,
	}
	a.worker = a.Worker()
	enqueueJob(t, a, "probe", 1)
	ran := make(chan error, 1)
	go func() {
		_, err := a.worker.RunOnce(context.Background())
		ran <- err
	}()
	<-started
	resetNow(t, a)
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, a.Store, `SELECT id FROM jobs`); len(got) != 0 {
		t.Errorf("jobs %q", got)
	}
	a.JobHandlers["after"] = jobs.Handler{Run: func(context.Context, jobs.Job) error { return nil }, Timeout: time.Minute}
	enqueueJob(t, a, "after", 1)
	if did, err := a.worker.RunOnce(context.Background()); !did || err != nil {
		t.Errorf("the worker did not go on: %v %v", did, err)
	}
}

// A full disk refuses the marker's text, and the reset is what frees the disk.
func TestDemo_ResetGoesOnWhenTheMarkerTextCannotBeWritten(t *testing.T) {
	a, log := demoApp(t)
	resetNow(t, a)
	upload := writeMedia(t, a, "media/uploads/2020/01/visitor.jpg")
	write := writeResetMarker
	t.Cleanup(func() { writeResetMarker = write })
	writeResetMarker = func(*os.Root) error { return syscall.ENOSPC }
	if err := a.ResetDemo(context.Background(), ResetOptions{Automatic: true}); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if upload() || a.InMaintenance() {
		t.Errorf("file %v, maintenance %v", upload(), a.InMaintenance())
	}
	if !strings.Contains(log.String(), "marker's text could not be written") {
		t.Errorf("not logged: %s", log.String())
	}
}

// The refusal of a family's folder in demo mode by mistake is mailed to one of
// them: it must not lead with the command that deletes everything.
func TestDemo_RefusalSaysWhatToCheckBeforeWiping(t *testing.T) {
	for _, msg := range []string{demoResetSkipped(notDemoAccounts), demoResetSkipped(notDemoFiles)} {
		check, wipe := strings.Index(msg, "remove KLOG_DEMO=true"), strings.Index(msg, "stop the server and run klog demo reset")
		if !strings.Contains(msg, "nothing was changed") || check < 0 || wipe < check {
			t.Errorf("%q", msg)
		}
	}
}

// D138: a reset nobody typed leaves a database it did not make.
func TestDemo_AutomaticResetRefusesADatabaseWithoutTheDemoAccount(t *testing.T) {
	a, log := demoApp(t)
	execute(t, a, `INSERT INTO users (name, email, password) VALUES ('family', 'family@example.test', 'p')`)
	there := writeMedia(t, a, "media/uploads/kept.jpg")
	s := startServing(t, a, ServeOptions{})
	scheduler, err := a.Scheduler()
	if err != nil {
		t.Fatal(err)
	}
	scheduler.RunDue(context.Background(), time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC))
	if got := rowsOf(t, a.Store, accountsSQL); !slices.Equal(got, []string{"family@example.test"}) || !there() || a.InMaintenance() {
		t.Errorf("accounts %q, file %v", got, there())
	}
	if n := strings.Count(log.String(), `"level":"ERROR","msg":"`+demoResetSkipped(notDemoAccounts)+`"`); n != 2 {
		t.Errorf("%d skips logged, want the start's and the schedule's: %s", n, log.String())
	}
	// With the demo's own accounts the reset runs.
	execute(t, a, `UPDATE users SET email = 'demo@example.com'`)
	scheduler.RunDue(context.Background(), time.Date(2026, 1, 1, 4, 0, 0, 0, time.UTC))
	if got := rowsOf(t, a.Store, accountsSQL); !slices.Equal(got, []string{"demo@example.com", "alex@example.com"}) || there() {
		t.Errorf("accounts %q, file %v", got, there())
	}
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

// D138: a folder that ran as a demo once and was then used for real still
// has the demo account, since accounts are never deleted.
func TestDemo_AutomaticResetRefusesADemoThatWasUsedForSomethingElse(t *testing.T) {
	for name, change := range map[string]string{
		"the demo account is deactivated": `UPDATE users SET deactivated_at = '2026-01-01 00:00:00' WHERE email = 'demo@example.com'`,
		"the co-parent is deactivated":    `UPDATE users SET deactivated_at = '2026-01-01 00:00:00' WHERE email = 'alex@example.com'`,
		"another account":                 `INSERT INTO users (name, email, password) VALUES ('family', 'family@example.test', 'p')`,
		"no demo account":                 `UPDATE users SET email = 'family@example.test' WHERE email = 'demo@example.com'`,
		"the co-parent alone":             `DELETE FROM memories; DELETE FROM users WHERE email = 'demo@example.com'`,
	} {
		t.Run(name, func(t *testing.T) {
			a, log := demoApp(t)
			resetNow(t, a)
			execute(t, a, change)
			before := rowsOf(t, a.Store, accountsSQL)
			there := writeMedia(t, a, "media/uploads/kept.jpg")
			if err := a.ResetDemo(context.Background(), ResetOptions{Automatic: true}); err != nil {
				t.Fatal(err)
			}
			if got := rowsOf(t, a.Store, accountsSQL); !slices.Equal(got, before) || !there() || a.InMaintenance() {
				t.Errorf("accounts %q, file %v", got, there())
			}
			if !strings.Contains(log.String(), demoResetSkipped(notDemoAccounts)) {
				t.Errorf("log %s", log.String())
			}
		})
	}
}

// D138: with no accounts, a database that is missing or new beside a family's
// files is not a fresh demo.
func TestDemo_AutomaticResetRefusesFilesWithoutAccounts(t *testing.T) {
	for _, name := range []string{"media/uploads/2020/01/kept.jpg", "chunks/some-upload/0.part"} {
		t.Run(name, func(t *testing.T) {
			a, log := demoApp(t)
			there := writeMedia(t, a, name)
			// Maintenance somebody else turned on excuses nothing.
			if err := config.SetMaintenance(a.Data, true); err != nil {
				t.Fatal(err)
			}
			if err := a.ResetDemo(context.Background(), ResetOptions{Automatic: true}); err != nil {
				t.Fatal(err)
			}
			if !there() || len(rowsOf(t, a.Store, accountsSQL)) != 0 {
				t.Error("the reset ran")
			}
			if !strings.Contains(log.String(), demoResetSkipped(notDemoFiles)) {
				t.Errorf("log %s", log.String())
			}
		})
	}
}

// A first reset that did not finish left its photos and no account: the next
// one, at the restart, finishes it.
func TestDemo_AutomaticResetFinishesAnUnfinishedFirstOne(t *testing.T) {
	a, _ := demoApp(t)
	// Folders alone are no files.
	if err := a.Data.MkdirAll("media/uploads/2020", 0o700); err != nil {
		t.Fatal(err)
	}
	repair := failSeeding(t, a)
	if err := a.ResetDemo(context.Background(), ResetOptions{Automatic: true}); err == nil {
		t.Fatal("the reset did not fail")
	}
	if files, err := holdsFiles(a.Data, "media"); err != nil || !files {
		t.Fatalf("the failed reset left no photo: %v", err)
	}
	repair()
	if err := a.ResetDemo(context.Background(), ResetOptions{Automatic: true}); err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, a.Store, accountsSQL); len(got) != 2 || a.InMaintenance() {
		t.Errorf("accounts %q", got)
	}
}

// The removals lock is held until the files and rows agree again, so a
// `klog backup --media` never copies one without the other.
func TestDemo_ResetHoldsTheRemovalsLockWhileFilesAndRowsDiffer(t *testing.T) {
	a, _ := demoApp(t)
	var free []string
	if err := a.ResetDemo(context.Background(), ResetOptions{Step: func(line string) {
		release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, false)
		if err != nil {
			t.Error(err)
		}
		if ok {
			release()
			free = append(free, line)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Rebuilding search index…", "Application is now live."}; !slices.Equal(free, want) {
		t.Errorf("the lock was free at %q, want %q", free, want)
	}
}

// A stop that arrives while a reset waits for a write changes nothing.
func TestDemo_ResetStoppedWhileWaitingChangesNothing(t *testing.T) {
	a, _ := demoApp(t)
	resetNow(t, a)
	before := rowsOf(t, a.Store, idsSQL)
	there := writeMedia(t, a, "media/uploads/kept.jpg")
	arrived := a.Gate.Generation()
	leave, ok := a.Gate.Enter(arrived)
	if !ok {
		t.Fatal("the gate is closed")
	}
	defer leave()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- a.ResetDemo(ctx, ResetOptions{}) }()
	waitFor(t, "the gate to close", func() bool { return a.Gate.Generation() != arrived })
	stop()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("reset: %v", err)
	}
	if got := rowsOf(t, a.Store, idsSQL); !slices.Equal(got, before) || !there() || a.InMaintenance() {
		t.Errorf("rows %q, file %v, maintenance %v", got, there(), a.InMaintenance())
	}
}

// A job that does not stop could write its outcome onto a new row that took
// its id, so the reset gives up before it changes anything.
func TestDemo_ResetThatCannotStopTheJobChangesNothing(t *testing.T) {
	old := resetWait
	resetWait = 20 * time.Millisecond
	defer func() { resetWait = old }()
	a, _ := demoApp(t)
	resetNow(t, a)
	before := rowsOf(t, a.Store, idsSQL)
	there := writeMedia(t, a, "media/uploads/kept.jpg")
	started, release := make(chan struct{}), make(chan struct{})
	a.JobHandlers["probe"] = jobs.Handler{
		Run:     func(context.Context, jobs.Job) error { close(started); <-release; return nil },
		Timeout: time.Minute,
	}
	a.worker = a.Worker()
	enqueueJob(t, a, "probe", 1)
	ran := make(chan error, 1)
	go func() {
		_, err := a.worker.RunOnce(context.Background())
		ran <- err
	}()
	<-started
	if err := a.ResetDemo(context.Background(), ResetOptions{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("reset: %v", err)
	}
	close(release)
	if err := <-ran; err != nil {
		t.Fatal(err)
	}
	if got := rowsOf(t, a.Store, idsSQL); !slices.Equal(got, before) || !there() || a.InMaintenance() {
		t.Errorf("rows %q, file %v, maintenance %v", got, there(), a.InMaintenance())
	}
}

// A running server's reset (the cron's) stops the worker Serve runs.
func TestServe_AResetStopsTheRunningJob(t *testing.T) {
	a, _ := demoApp(t)
	tuneScheduler = func(s *jobs.Scheduler) { s.Tasks = nil }
	defer func() { tuneScheduler = nil }()
	started, stopped, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a.JobHandlers["probe"] = jobs.Handler{
		Run: func(ctx context.Context, _ jobs.Job) error {
			close(started)
			select {
			case <-ctx.Done():
				close(stopped)
				return ctx.Err()
			case <-release:
				return nil
			}
		},
		Timeout: time.Minute,
	}
	s := startServing(t, a, ServeOptions{})
	enqueueJob(t, a, "probe", 1)
	a.WakeJobs()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not start")
	}
	resetNow(t, a)
	select {
	case <-stopped:
	default:
		t.Error("the reset left the job running")
	}
	close(release)
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}
