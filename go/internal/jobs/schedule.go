package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/diegovogel/klog/internal/cron"
)

// Task is a scheduled task (routes/console.php).
type Task struct {
	Name     string
	Schedule cron.Schedule
	// When, when set, is asked as the task's turn comes (Laravel's when()).
	When func(context.Context) (bool, error)
	Run  func(context.Context) error
}

// taskTimeout bounds one run, so a task stuck on a lock cannot hold back
// every task queued behind it for good.
const taskTimeout = time.Hour

// Scheduler runs the tasks due at each minute, in UTC, one after another
// (architecture 8.2): never two at once, and a minute that passed while it
// was not looking is not replayed, as with cron.
type Scheduler struct {
	Tasks []Task
	Now   func() time.Time
	// Paused, when set, is maintenance mode: no task starts while it says
	// so, and a task due then is dropped.
	Paused func() bool
	// Sleep waits d or until ctx ends, then returning its error. Nil: a
	// timer.
	Sleep  func(ctx context.Context, d time.Duration) error
	Logger *slog.Logger
}

// Run runs the due tasks of every minute that begins from now on, until ctx
// ends and the task then running has returned. A runner goroutine does the
// work, so a long task does not make a later minute pass unseen.
func (s *Scheduler) Run(ctx context.Context) {
	sleep := s.Sleep
	if sleep == nil {
		sleep = timerSleep
	}
	// A task is queued or running at most once, so a send never blocks.
	queue := make(chan int, len(s.Tasks))
	held := make([]atomic.Bool, len(s.Tasks))

	runCtx, stop := context.WithCancel(ctx)
	var runner sync.WaitGroup
	defer runner.Wait()
	defer stop()
	runner.Go(func() {
		for {
			select {
			case <-runCtx.Done():
				return
			case i := <-queue:
				if runCtx.Err() != nil {
					return
				}
				func() {
					defer held[i].Store(false)
					s.run(runCtx, s.Tasks[i])
				}()
			}
		}
	})

	// The minute under way at the start is not run.
	last := s.Now().Truncate(time.Minute)
	for ctx.Err() == nil {
		now := s.Now()
		minute := now.Truncate(time.Minute)
		// A clock stepped back reruns no minute. A step of three hours or
		// more is a corrected clock, which goes on from there.
		if minute.After(last) || last.Sub(minute) >= 3*time.Hour {
			last = minute
			for i, t := range s.Tasks {
				switch {
				case !t.Schedule.Match(minute):
				case s.paused():
					s.skipped(ctx, t)
				case !held[i].CompareAndSwap(false, true):
					s.Logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelError,
						fmt.Sprintf("Scheduled task %s has not finished its last run; this one is skipped", t.Name),
						slog.String("task", t.Name))
				default:
					queue <- i
				}
			}
		}
		if sleep(ctx, minute.Add(time.Minute).Sub(now)) != nil {
			return
		}
	}
}

// RunDue runs the tasks due at t, in order, before it returns (tests).
func (s *Scheduler) RunDue(ctx context.Context, t time.Time) {
	for _, task := range s.Tasks {
		if task.Schedule.Match(t) {
			s.run(ctx, task)
		}
	}
}

func (s *Scheduler) paused() bool { return s.Paused != nil && s.Paused() }

func (s *Scheduler) skipped(ctx context.Context, t Task) {
	s.Logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelDebug, "A scheduled task was skipped for maintenance mode",
		slog.String("task", t.Name))
}

// run runs one task whose turn has come. Its failure, or its panic, is
// logged at error once, as Laravel reports it; the next task still runs. A
// failure when ctx has ended is the stop's doing (an interrupted query, not
// only context.Canceled) and is not logged.
func (s *Scheduler) run(ctx context.Context, t Task) {
	if s.paused() {
		s.skipped(ctx, t)
		return
	}
	logCtx, name := context.WithoutCancel(ctx), slog.String("task", t.Name)
	defer func() {
		if v := recover(); v != nil {
			s.Logger.LogAttrs(logCtx, slog.LevelError, fmt.Sprint("panic: ", v), name, slog.String("stack", string(debug.Stack())))
		}
	}()
	taskCtx, cancel := context.WithTimeout(ctx, taskTimeout)
	defer cancel()
	err := func() error {
		if t.When != nil {
			if due, err := t.When(taskCtx); err != nil || !due {
				return err
			}
		}
		s.Logger.LogAttrs(logCtx, slog.LevelDebug, "Running a scheduled task", name)
		defer s.Logger.LogAttrs(logCtx, slog.LevelDebug, "A scheduled task ended", name)
		return t.Run(taskCtx)
	}()
	if err != nil && ctx.Err() == nil {
		attrs := []slog.Attr{name, slog.Any("err", err)}
		// What an error keeps out of its text, as web.Server.logError adds it.
		var detailed interface{ LogAttrs() []slog.Attr }
		if errors.As(err, &detailed) {
			attrs = append(attrs, detailed.LogAttrs()...)
		}
		s.Logger.LogAttrs(logCtx, slog.LevelError, err.Error(), attrs...)
	}
}

// timerSleep waits d or until ctx ends.
func timerSleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
