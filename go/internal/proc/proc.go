// Package proc is the only package that starts programs (architecture 9.1).
// A child gets the null device as stdin, an environment built from scratch,
// its own process group that a timeout or a cancel kills whole, bounded
// output buffers, and optionally the heavy-program gate and an output file
// size cap through util-linux's prlimit.
package proc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Cmd is one program run.
type Cmd struct {
	// Path is the program's absolute path, resolved at startup (Resolve).
	Path string
	Args []string
	// Dir is the absolute work folder, inside the owner's data/tmp/<pid>/
	// (architecture 9.2). It is also the child's HOME and TMPDIR.
	Dir     string
	Timeout time.Duration
	// MaxStdout is how many bytes of stdout are kept, from the start; the
	// rest is discarded and reported in Result.Truncated.
	MaxStdout int64
	// MaxStderr is how many bytes of stderr are kept, from the end (the
	// tail holds a converter's error).
	MaxStderr int64
	// Heavy runs the program under Exec.Heavy, the data/heavy.lock gate
	// (ffmpeg, the libheif tools, Chromium).
	Heavy bool
	// FSize, when above 0 and Exec.Prlimit is set, caps the size of every
	// file the program writes: it runs as `prlimit --fsize=FSize -- Path
	// Args...`, and a program that goes past it ends with SIGXFSZ in
	// Result.Signal. Without Prlimit (macOS) the caller checks sizes after
	// the run (architecture 9.5).
	FSize int64
	// ShortTemp gives the program a TMPDIR of its own directly under /tmp,
	// in place of Dir, removed once it has ended: Chromium makes a Unix
	// socket in TMPDIR, whose path the system limits to about 100 bytes,
	// which a work folder under a data folder easily passes.
	ShortTemp bool
}

// Result is how a program ended and what it printed.
type Result struct {
	// ExitCode is the program's exit status, or -1 when a signal ended it.
	ExitCode int
	// Signal is the signal that ended the program, or 0.
	Signal syscall.Signal
	// Stdout is at most MaxStdout bytes from the start; Stderr at most
	// MaxStderr bytes from the end.
	Stdout, Stderr []byte
	// Truncated reports that stdout had more than MaxStdout bytes. Stderr
	// is cut to its tail without a report: only stdout is parsed.
	Truncated bool
}

// Runner runs programs: Exec in production, testkit.Runner in tests. A
// program that ran and exited, with any status, is a nil error; the error
// is for a program that could not start, was killed by its timeout (the
// error wraps context.DeadlineExceeded) or by ctx, or left its output open.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}

// DefaultPath is a child's PATH when Exec.Path is empty.
const DefaultPath = "/usr/local/bin:/usr/bin:/bin"

// ErrNoHeavyGate is Run's error for a Heavy command when Exec.Heavy is nil,
// so a server wired without the gate fails loudly instead of running two
// converters side by side on a 2 GB machine.
var ErrNoHeavyGate = errors.New("proc: heavy command but no heavy gate")

// ErrHeavyWait is a Heavy command that never started, because its wait for
// the gate ended first.
var ErrHeavyWait = errors.New("proc: waiting for the heavy gate")

// waitDelay is how long Wait waits for the output pipes after the program
// ended (killed or not), for a child that left them open in a process that
// escaped the group (architecture 9.1). A variable so a test can shorten it.
var waitDelay = 5 * time.Second

// Exec is the production Runner.
type Exec struct {
	// Prlimit is util-linux's prlimit, absolute; empty on macOS, where FSize
	// is not enforced here.
	Prlimit string
	// Heavy takes the heavy-program gate, waiting while ctx allows; the app
	// wires it to an exclusive flock on data/heavy.lock.
	Heavy func(ctx context.Context) (release func(), err error)
	// Path is the child's PATH; DefaultPath when empty.
	Path string
}

// Run runs c and waits for it. See Runner for what is an error.
func (e *Exec) Run(ctx context.Context, c Cmd) (Result, error) {
	if err := e.check(c); err != nil {
		return Result{}, err
	}
	release, err := e.acquire(ctx, c)
	if err != nil {
		return Result{}, err
	}
	defer release()
	temp, removeTemp, err := tempFor(c)
	if err != nil {
		return Result{}, err
	}
	defer removeTemp()

	runCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	stdout := &headBuffer{max: c.MaxStdout}
	stderr := &tailBuffer{max: c.MaxStderr}
	cmd := e.command(runCtx, c, temp)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	unlock := lockThread()
	defer unlock()
	if err := cmd.Start(); err != nil {
		return Result{}, startError(ctx, runCtx, c, cmd.Path, err)
	}
	waitErr := cmd.Wait()

	r, err := finished(ctx, runCtx, c, cmd, waitErr)
	r.Stdout, r.Stderr, r.Truncated = stdout.bytes(), stderr.bytes(), stdout.dropped
	if err != nil {
		return r, err
	}
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		return r, fmt.Errorf("proc: %s ended but its output stayed open for %s: %w", c.Path, waitDelay, waitErr)
	}
	return r, nil
}

// check refuses a Cmd before anything is started.
func (e *Exec) check(c Cmd) error {
	if !filepath.IsAbs(c.Path) {
		return fmt.Errorf("proc: program path %q is not absolute", c.Path)
	}
	if !filepath.IsAbs(c.Dir) {
		return fmt.Errorf("proc: work folder %q is not absolute", c.Dir)
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("proc: %s has no timeout", c.Path)
	}
	if e.Prlimit != "" && !filepath.IsAbs(e.Prlimit) {
		return fmt.Errorf("proc: prlimit path %q is not absolute", e.Prlimit)
	}
	return nil
}

// acquire takes the heavy gate for a Heavy command, and does nothing for
// another.
func (e *Exec) acquire(ctx context.Context, c Cmd) (release func(), err error) {
	if !c.Heavy {
		return func() {}, nil
	}
	if e.Heavy == nil {
		return nil, ErrNoHeavyGate
	}
	release, err = e.Heavy(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w for %s: %w", ErrHeavyWait, c.Path, err)
	}
	if release == nil {
		return nil, fmt.Errorf("proc: the heavy gate for %s returned no release", c.Path)
	}
	return release, nil
}

// tempFor is the folder c's program gets as TMPDIR, and what removes it
// afterwards.
func tempFor(c Cmd) (dir string, remove func(), err error) {
	if !c.ShortTemp {
		return c.Dir, func() {}, nil
	}
	// The name says whose it is, for RemoveShortTemps.
	if dir, err = os.MkdirTemp(shortTempRoot, shortTempPrefix(os.Getpid())); err != nil {
		return "", nil, fmt.Errorf("proc: a temporary folder for %s: %w", c.Path, err)
	}
	// What cannot be removed is left to the system's cleaning of /tmp.
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

const shortTempRoot = "/tmp"

func shortTempPrefix(pid int) string { return "klog-" + strconv.Itoa(pid) + "-" }

// RemoveShortTemps removes the ShortTemp folders of process pid, which a
// killed klog leaves behind. It does nothing while another process has that
// id. Another user's folders cannot be removed, and are left.
func RemoveShortTemps(pid int) {
	if pid != os.Getpid() && !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return
	}
	// The pattern is digits between fixed text, so it cannot be malformed.
	dirs, _ := filepath.Glob(filepath.Join(shortTempRoot, shortTempPrefix(pid)+"*"))
	for _, dir := range dirs {
		_ = os.RemoveAll(dir)
	}
}

// RemoveFolder removes dir from root, trying again while it fails: a program
// killed a moment ago may still be finishing a file in it.
func RemoveFolder(root *os.Root, dir string) (err error) {
	for range 5 {
		if err = root.RemoveAll(dir); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("removing %s: %w", dir, err)
}

// command is c ready to start, without its output: in its own process group,
// which ctx's end kills whole, with an environment built from scratch.
func (e *Exec) command(ctx context.Context, c Cmd, temp string) *exec.Cmd {
	path, args := c.Path, c.Args
	if c.FSize > 0 && e.Prlimit != "" {
		path = e.Prlimit
		args = append([]string{"--fsize=" + strconv.FormatInt(c.FSize, 10), "--", c.Path}, c.Args...)
	}
	childPath := e.Path
	if childPath == "" {
		childPath = DefaultPath
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = c.Dir
	cmd.Env = []string{"PATH=" + childPath, "HOME=" + c.Dir, "LANG=C.UTF-8", "TMPDIR=" + temp}
	cmd.SysProcAttr = sysProcAttr()
	// The group is the program and every child it forked, which a kill of
	// the leader alone would leave running.
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	cmd.WaitDelay = waitDelay
	return cmd
}

// killGroup SIGKILLs the process group pid leads. A group that is gone is
// not an error.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func startError(ctx, runCtx context.Context, c Cmd, path string, err error) error {
	if ctxErr := ended(ctx, runCtx, c); ctxErr != nil {
		return ctxErr
	}
	return fmt.Errorf("proc: starting %s: %w", path, err)
}

// finished reads how a waited-for command ended. The error is for a run its
// context stopped.
func finished(ctx, runCtx context.Context, c Cmd, cmd *exec.Cmd, waitErr error) (Result, error) {
	state := cmd.ProcessState
	if state == nil {
		return Result{}, fmt.Errorf("proc: waiting for %s: %w", c.Path, waitErr)
	}
	r := Result{ExitCode: state.ExitCode()}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		r.Signal = status.Signal()
	}
	if !state.Success() {
		return r, ended(ctx, runCtx, c)
	}
	return r, nil
}

// ended is the error for a run its context stopped: the caller's ctx, or
// the run's own timeout. It is nil while neither is done.
func ended(ctx, runCtx context.Context, c Cmd) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("proc: %s stopped: %w", c.Path, err)
	}
	if err := runCtx.Err(); err != nil {
		return fmt.Errorf("proc: %s timed out after %s: %w", c.Path, c.Timeout, err)
	}
	return nil
}

// headBuffer keeps the first max bytes written to it.
type headBuffer struct {
	max     int64
	buf     []byte
	dropped bool
}

func (b *headBuffer) Write(p []byte) (int, error) {
	room := max(b.max-int64(len(b.buf)), 0)
	if int64(len(p)) > room {
		b.buf = append(b.buf, p[:room]...)
		b.dropped = true
	} else {
		b.buf = append(b.buf, p...)
	}
	return len(p), nil
}

func (b *headBuffer) bytes() []byte { return b.buf }

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int64
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	if b.max <= 0 {
		return len(p), nil
	}
	if int64(len(p)) >= b.max {
		b.buf = append(b.buf[:0], p[int64(len(p))-b.max:]...)
		return len(p), nil
	}
	if over := int64(len(b.buf)+len(p)) - b.max; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *tailBuffer) bytes() []byte { return b.buf }
