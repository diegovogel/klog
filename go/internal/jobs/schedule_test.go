package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/cron"
	"github.com/diegovogel/klog/internal/jobs"
)

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", "2026-01-15 "+s)
	if err != nil {
		panic(err)
	}
	return t
}

// events is what the tasks did, in order.
type events struct {
	mu sync.Mutex
	l  []string
	c  chan string
}

func newEvents() *events { return &events{c: make(chan string, 100)} }

func (e *events) add(s string) {
	e.mu.Lock()
	e.l = append(e.l, s)
	e.mu.Unlock()
	e.c <- s
}

func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.l)
}

// wait reads events until s.
func (e *events) wait(t *testing.T, s string) {
	t.Helper()
	for receive(t, e.c, "the event "+s) != s {
	}
}

func task(t *testing.T, name, expr string, run func(context.Context) error) jobs.Task {
	t.Helper()
	s, err := cron.Parse(expr)
	if err != nil {
		t.Fatal(err)
	}
	return jobs.Task{Name: name, Schedule: s, Run: run}
}

// recorder is a task that records its name.
func recorder(t *testing.T, ev *events, name, expr string) jobs.Task {
	return task(t, name, expr, func(context.Context) error { ev.add(name); return nil })
}

// loop drives a running Scheduler: each tick moves its clock and waits
// until the minute loop has dealt with that time.
type loop struct {
	t      *testing.T
	mu     sync.Mutex
	now    time.Time
	asleep chan time.Duration
	wake   chan time.Time
	logs   *logBuffer
	paused atomic.Bool
	done   chan struct{}
	stop   context.CancelFunc
}

func start(t *testing.T, now time.Time, tasks ...jobs.Task) *loop {
	t.Helper()
	l := &loop{t: t, now: now, asleep: make(chan time.Duration), wake: make(chan time.Time),
		logs: &logBuffer{}, done: make(chan struct{})}
	s := &jobs.Scheduler{
		Tasks: tasks,
		Now: func() time.Time {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.now
		},
		Paused: l.paused.Load,
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case l.asleep <- d:
			case <-ctx.Done():
				return ctx.Err()
			}
			select {
			case now := <-l.wake:
				l.mu.Lock()
				l.now = now
				l.mu.Unlock()
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		Logger: slog.New(slog.NewJSONHandler(l.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.stop = cancel
	go func() { defer close(l.done); s.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		receive(t, l.done, "the scheduler to stop")
	})
	receive(t, l.asleep, "the first sleep")
	return l
}

// tick wakes the loop at now and returns how long it then sleeps.
func (l *loop) tick(now time.Time) time.Duration {
	l.t.Helper()
	select {
	case l.wake <- now:
	case <-time.After(30 * time.Second):
		l.t.Fatal("the scheduler is not asleep")
	}
	return receive(l.t, l.asleep, "the next sleep")
}

func (l *loop) errorMessages() []string {
	var out []string
	for _, r := range l.logs.errorRecords(l.t) {
		out = append(out, r["msg"].(string))
	}
	return out
}

// TestScheduler_RunsDueTasksInOrder: the minute under way at the start is
// not run, a wake before the next minute runs nothing and sleeps the rest,
// and the tasks of a minute run one after another in the table's order.
func TestScheduler_RunsDueTasksInOrder(t *testing.T) {
	ev := newEvents()
	l := start(t, at("01:00:30"),
		recorder(t, ev, "first", "1 1 * * *"),
		recorder(t, ev, "started", "0 1 * * *"),
		recorder(t, ev, "second", "1 1 * * *"),
	)
	if d := l.tick(at("01:00:59").Add(900 * time.Millisecond)); d != 100*time.Millisecond {
		t.Errorf("slept %v, want the rest of the minute", d)
	}
	if d := l.tick(at("01:01:00")); d != time.Minute {
		t.Errorf("slept %v", d)
	}
	ev.wait(t, "second")
	if got := ev.all(); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("ran %q", got)
	}
}

// TestScheduler_ASlowTaskIsNotQueuedTwiceAndLosesNoOther: a task still
// running at its next minute is skipped with an error; one due meanwhile
// waits its turn.
func TestScheduler_ASlowTaskIsNotQueuedTwiceAndLosesNoOther(t *testing.T) {
	ev := newEvents()
	release := make(chan struct{})
	var runs atomic.Int32
	slow := task(t, "slow", "* * * * *", func(ctx context.Context) error {
		n := runs.Add(1)
		if n == 1 {
			ev.add("slow started")
			<-release
		}
		ev.add("slow")
		return nil
	})
	l := start(t, at("00:00:00"), slow, recorder(t, ev, "other", "2 0 * * *"))
	l.tick(at("00:01:00"))
	ev.wait(t, "slow started")
	l.tick(at("00:02:00"))
	want := []string{"Scheduled task slow has not finished its last run; this one is skipped"}
	if got := l.errorMessages(); !slices.Equal(got, want) {
		t.Errorf("errors %q", got)
	}
	close(release)
	ev.wait(t, "other")
	if runs.Load() != 1 {
		t.Errorf("slow ran %d times", runs.Load())
	}
	// Its turn comes again once it has ended.
	l.tick(at("00:03:00"))
	ev.wait(t, "slow")
}

// TestScheduler_DropsWhatIsDueInMaintenance: a task due in maintenance mode,
// or still queued when it begins, does not run, then or later.
func TestScheduler_DropsWhatIsDueInMaintenance(t *testing.T) {
	ev := newEvents()
	release := make(chan struct{})
	slow := task(t, "slow", "5 0 * * *", func(context.Context) error {
		ev.add("slow")
		<-release
		return nil
	})
	l := start(t, at("00:00:00"), recorder(t, ev, "one", "1 0 * * *"), slow, recorder(t, ev, "queued", "5 0 * * *"),
		recorder(t, ev, "last", "7 0 * * *"))
	l.paused.Store(true)
	l.tick(at("00:01:00"))
	l.paused.Store(false)
	l.tick(at("00:02:00"))
	l.tick(at("00:05:00"))
	ev.wait(t, "slow")
	l.paused.Store(true)
	close(release)
	// The queued one is dropped as its turn comes, which the log shows.
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(l.logs.String(), `maintenance mode","task":"queued"`) {
		if time.Now().After(deadline) {
			t.Fatalf("the queued task was not skipped: %s", l.logs.String())
		}
		time.Sleep(time.Millisecond)
	}
	l.paused.Store(false)
	l.tick(at("00:07:00"))
	ev.wait(t, "last")
	if got := ev.all(); !slices.Equal(got, []string{"slow", "last"}) {
		t.Errorf("ran %q", got)
	}
	if got := l.errorMessages(); got != nil {
		t.Errorf("errors %q", got)
	}
}

// TestScheduler_ClockJumps: minutes jumped over are not replayed, and a
// clock set back a little reruns none; one corrected by three hours or more
// goes on from its new time.
func TestScheduler_ClockJumps(t *testing.T) {
	ev := newEvents()
	l := start(t, at("00:58:00"), recorder(t, ev, "one", "0 1 * * *"), recorder(t, ev, "two", "0 2 * * *"),
		recorder(t, ev, "five", "0 5 * * *"), recorder(t, ev, "before", "59 0 * * *"))
	l.tick(at("05:00:00"))
	ev.wait(t, "five")
	// Four hours back: a corrected clock, which goes on from there.
	l.tick(at("01:00:00"))
	ev.wait(t, "one")
	// A minute back and forward again reruns nothing.
	l.tick(at("00:59:00"))
	l.tick(at("01:00:00"))
	l.tick(at("02:00:00"))
	ev.wait(t, "two")
	if got := ev.all(); !slices.Equal(got, []string{"five", "one", "two"}) {
		t.Errorf("ran %q", got)
	}
}

// TestScheduler_Stop: Run ends once the running task has, what that task
// then returns is the stop's doing and is not logged, and nothing queued
// behind it starts.
func TestScheduler_Stop(t *testing.T) {
	ev := newEvents()
	l := start(t, at("00:00:00"), task(t, "slow", "1 0 * * *", func(ctx context.Context) error {
		ev.add("slow")
		<-ctx.Done()
		return errors.New("interrupted (9)")
	}), recorder(t, ev, "queued", "1 0 * * *"))
	l.tick(at("00:01:00"))
	ev.wait(t, "slow")
	l.stop()
	receive(t, l.done, "Run to return")
	if got := ev.all(); !slices.Equal(got, []string{"slow"}) {
		t.Errorf("ran %q", got)
	}
	if got := l.errorMessages(); got != nil {
		t.Errorf("errors %q", got)
	}
}

// TestScheduler_LogsFailuresAndGoesOn: a failure and a panic, of the
// condition too, are logged once at error with the task's name; the next
// task still runs, and a run has a deadline.
func TestScheduler_LogsFailuresAndGoesOn(t *testing.T) {
	ev := newEvents()
	logs := &logBuffer{}
	due := func(ok bool, err error) func(context.Context) (bool, error) {
		return func(context.Context) (bool, error) { return ok, err }
	}
	with := func(task jobs.Task, when func(context.Context) (bool, error)) jobs.Task {
		task.When = when
		return task
	}
	daily := func(name string, run func(context.Context) error) jobs.Task { return task(t, name, "@daily", run) }
	s := &jobs.Scheduler{Logger: slog.New(slog.NewJSONHandler(logs, nil)), Tasks: []jobs.Task{
		daily("fails", func(context.Context) error { return errors.New("no luck") }),
		daily("panics", func(context.Context) error { panic("oh") }),
		with(recorder(t, ev, "not due", "@daily"), due(false, nil)),
		with(recorder(t, ev, "condition fails", "@daily"), due(true, errors.New("cannot tell"))),
		with(recorder(t, ev, "condition panics", "@daily"), func(context.Context) (bool, error) { panic("ouch") }),
		recorder(t, ev, "not now", "30 3 * * *"),
		with(daily("deadline", func(ctx context.Context) error {
			d, ok := ctx.Deadline()
			if left := time.Until(d); !ok || left > time.Hour || left < 50*time.Minute {
				t.Errorf("deadline %v %v", d, ok)
			}
			ev.add("deadline")
			return nil
		}), due(true, nil)),
	}}
	s.RunDue(context.Background(), at("00:00:00"))
	if got := ev.all(); !slices.Equal(got, []string{"deadline"}) {
		t.Errorf("ran %q", got)
	}
	var got []string
	for _, r := range logs.errorRecords(t) {
		got = append(got, r["task"].(string)+": "+r["msg"].(string))
		if strings.HasPrefix(r["msg"].(string), "panic: ") != (r["stack"] != nil) ||
			(r["stack"] == nil) != (r["err"] != nil) {
			t.Errorf("record %v", r)
		}
	}
	want := []string{"fails: no luck", "panics: panic: oh", "condition fails: cannot tell", "condition panics: panic: ouch"}
	if !slices.Equal(got, want) {
		t.Errorf("errors %q, want %q", got, want)
	}

	s.Paused = func() bool { return true }
	s.RunDue(context.Background(), at("00:00:00"))
	if n := len(logs.errorRecords(t)); n != len(want) || len(ev.all()) != 1 {
		t.Errorf("tasks ran in maintenance mode: %d records, %q", n, ev.all())
	}
}

// detailedError keeps a detail out of its text, as an upload's errors do.
type detailedError struct{}

func (detailedError) Error() string { return "cleanup failed" }
func (detailedError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.String("upload_id", "the-session")}
}

// TestScheduler_LogsWhatAnErrorKeepsOutOfItsText: a task's error is logged
// with what it leaves out of its message.
func TestScheduler_LogsWhatAnErrorKeepsOutOfItsText(t *testing.T) {
	ev := newEvents()
	l := start(t, at("00:00:00"), task(t, "cleanup", "1 0 * * *", func(context.Context) error {
		return fmt.Errorf("run: %w", detailedError{})
	}), recorder(t, ev, "after", "1 0 * * *"))
	l.tick(at("00:01:00"))
	ev.wait(t, "after")
	records := l.logs.errorRecords(t)
	if len(records) != 1 || records[0]["msg"] != "run: cleanup failed" || records[0]["upload_id"] != "the-session" {
		t.Errorf("records %v", records)
	}
}
