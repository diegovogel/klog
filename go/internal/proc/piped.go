package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// Piped is a running program spoken to over two pipes, as Chromium's
// --remote-debugging-pipe wants: the program reads fd 3 and writes fd 4.
// Whoever starts one must Wait for it, which releases the heavy gate and
// closes the pipes.
type Piped struct {
	// In is the program's fd 3, Out its fd 4.
	In  io.WriteCloser
	Out io.ReadCloser

	pid  int
	done chan struct{} // closed once the program is reaped and its group killed

	mu     sync.Mutex
	reaped bool

	res     Result
	err     error
	release func()
	once    sync.Once
}

// PID is the program's process id, which is also its process group.
func (p *Piped) PID() int { return p.pid }

// Kill SIGKILLs the program's process group and closes In, so that a write
// blocked on it returns even while a child that left the group holds the
// other end. It is safe to repeat and to call after the program has ended.
func (p *Piped) Kill() {
	defer func() { _ = p.In.Close() }()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reaped {
		_ = killGroup(p.pid)
	}
}

// Wait waits for the program to end, then releases the heavy gate, closes
// the pipes and removes a ShortTemp. The error and the Result are Run's, without stdout. It is safe
// to repeat.
func (p *Piped) Wait() (Result, error) {
	<-p.done
	p.once.Do(func() {
		_ = p.In.Close()
		_ = p.Out.Close()
		p.release()
	})
	return p.res, p.err
}

// StartPiped starts c with the two pipes, under Run's rules. c.Timeout is
// for the program's whole life, and ctx's end kills it too. Its stdout is
// discarded, and Result keeps the last MaxStderr bytes of its stderr.
//
// The group is killed again once the program ends, so a child it left
// behind goes with it.
func (e *Exec) StartPiped(ctx context.Context, c Cmd) (_ *Piped, err error) {
	if err := e.check(c); err != nil {
		return nil, err
	}
	release, err := e.acquire(ctx, c)
	if err != nil {
		return nil, err
	}
	temp, removeTemp, err := tempFor(c)
	if err != nil {
		release()
		return nil, err
	}
	var files []*os.File
	defer func() {
		if err != nil {
			for _, f := range files {
				_ = f.Close()
			}
			removeTemp()
			release()
		}
	}()
	pipe := func() (r, w *os.File, err error) {
		if r, w, err = os.Pipe(); err != nil {
			return nil, nil, fmt.Errorf("proc: a pipe for %s: %w", c.Path, err)
		}
		files = append(files, r, w)
		return r, w, nil
	}
	childIn, in, err := pipe()
	if err != nil {
		return nil, err
	}
	out, childOut, err := pipe()
	if err != nil {
		return nil, err
	}
	errOut, childErr, err := pipe()
	if err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	cmd := e.command(runCtx, c, temp)
	cmd.ExtraFiles = []*os.File{childIn, childOut}
	// A file, not a buffer: Wait then returns when the program ends, without
	// waiting for a child that still holds its stderr.
	cmd.Stderr = childErr

	p := &Piped{In: in, Out: out, done: make(chan struct{}), release: func() {
		removeTemp()
		release()
	}}
	stderr := &tailBuffer{max: c.MaxStderr}
	copied := make(chan struct{})
	started := make(chan error)
	go func() {
		// The parent-death signal belongs to the thread that starts the
		// program, so one goroutine holds it from start to wait.
		unlock := lockThread()
		defer unlock()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		p.pid = cmd.Process.Pid
		started <- nil
		waitErr := cmd.Wait()

		p.mu.Lock()
		p.reaped = true
		_ = killGroup(p.pid)
		p.mu.Unlock()
		select {
		case <-copied:
		case <-time.After(waitDelay):
			// A child that left the group still holds stderr.
			_ = errOut.Close()
			<-copied
		}
		_ = errOut.Close()
		p.res, p.err = finished(ctx, runCtx, c, cmd, waitErr)
		p.res.Stderr = stderr.bytes()
		cancel()
		close(p.done)
	}()

	startErr := <-started
	_, _, _ = childIn.Close(), childOut.Close(), childErr.Close()
	if startErr != nil {
		err = startError(ctx, runCtx, c, cmd.Path, startErr)
		cancel()
		return nil, err
	}
	go func() {
		defer close(copied)
		// Ends at EOF, or with the close above.
		if _, err := io.Copy(stderr, errOut); err != nil && !errors.Is(err, os.ErrClosed) {
			_, _ = fmt.Fprintf(stderr, "\nproc: reading stderr: %v", err)
		}
	}()
	return p, nil
}
