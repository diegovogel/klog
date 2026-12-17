package testkit

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"syscall"
	"testing"

	"github.com/diegovogel/klog/internal/proc"
)

// Step is one expected program run of a scripted Runner.
type Step struct {
	// Path is the program the call must name; empty accepts any.
	Path string
	// Args are the arguments the call must pass, exactly; nil accepts any.
	Args []string
	// Result and Err are what the call returns.
	Result proc.Result
	Err    error
	// Do, when set, runs in place of returning Result and Err, so a step
	// can write the files a real program would (its output in Cmd.Dir).
	Do func(ctx context.Context, c proc.Cmd) (proc.Result, error)
	// Block makes the call wait until its context is done, then return as
	// Exec does for a killed program: Result with ExitCode -1 and Signal
	// SIGKILL when Result is zero, and an error wrapping the context's.
	Block bool
	// Started, when set, is closed as the call begins, so a test can act
	// while the program "runs".
	Started chan struct{}
}

// Runner is a scripted proc.Runner (architecture 9.1, 13.2): each call
// takes the next Step, a call that does not match its step fails the test,
// and steps left unused at the end of the test fail it too. It is safe for
// concurrent use; calls are matched in the order they arrive.
type Runner struct {
	t     testing.TB
	mu    sync.Mutex
	steps []Step
	calls []proc.Cmd
}

// NewRunner returns a Runner expecting steps, in order.
func NewRunner(t testing.TB, steps ...Step) *Runner {
	t.Helper()
	r := &Runner{t: t, steps: slices.Clone(steps)}
	t.Cleanup(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, s := range r.steps {
			t.Errorf("testkit.Runner: expected program %s %q never ran", s.Path, s.Args)
		}
	})
	return r
}

// Expect appends steps to the script.
func (r *Runner) Expect(steps ...Step) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, steps...)
}

// Calls returns every command run so far, matched or not, in order.
func (r *Runner) Calls() []proc.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// Run takes the next step for c.
func (r *Runner) Run(ctx context.Context, c proc.Cmd) (proc.Result, error) {
	r.mu.Lock()
	r.calls = append(r.calls, c)
	if len(r.steps) == 0 {
		r.mu.Unlock()
		r.t.Errorf("testkit.Runner: unexpected program %s %q", c.Path, c.Args)
		return proc.Result{}, fmt.Errorf("testkit.Runner: unexpected program %s", c.Path)
	}
	s := r.steps[0]
	r.steps = r.steps[1:]
	r.mu.Unlock()

	if (s.Path != "" && s.Path != c.Path) || (s.Args != nil && !slices.Equal(s.Args, c.Args)) {
		r.t.Errorf("testkit.Runner: ran %s %q, want %s %q", c.Path, c.Args, s.Path, s.Args)
		return proc.Result{}, fmt.Errorf("testkit.Runner: %s does not match the script", c.Path)
	}
	if s.Started != nil {
		close(s.Started)
	}
	if s.Block {
		<-ctx.Done()
		res := s.Result
		if res.ExitCode == 0 && res.Signal == 0 {
			res.ExitCode, res.Signal = -1, syscall.SIGKILL
		}
		return res, fmt.Errorf("testkit.Runner: %s stopped: %w", c.Path, ctx.Err())
	}
	if s.Do != nil {
		return s.Do(ctx, c)
	}
	return s.Result, s.Err
}

var _ proc.Runner = (*Runner)(nil)
