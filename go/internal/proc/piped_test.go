package proc

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func startPiped(t *testing.T, ctx context.Context, e *Exec, c Cmd) *Piped {
	t.Helper()
	if c.Dir == "" {
		c.Dir = t.TempDir()
	}
	p, err := e.StartPiped(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Kill()
		_, _ = p.Wait()
	})
	return p
}

func TestPiped_SpeaksOverFD3And4(t *testing.T) {
	p := startPiped(t, context.Background(), &Exec{}, sh(`echo noise; echo oops >&2; cat <&3 >&4`))
	if _, err := io.WriteString(p.In, "hello\x00"); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 6)
	if _, err := io.ReadFull(p.Out, got); err != nil || string(got) != "hello\x00" {
		t.Fatalf("read %q: %v", got, err)
	}
	// Closing fd 3 ends cat, and so the program.
	if err := p.In.Close(); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(p.Out)
	if err != nil || len(rest) != 0 {
		t.Errorf("after the input closed: %q, %v", rest, err)
	}
	r, err := p.Wait()
	if err != nil || r.ExitCode != 0 || string(r.Stderr) != "oops\n" || len(r.Stdout) != 0 {
		t.Errorf("result %+v, %v", r, err)
	}
	// Both are safe to repeat.
	p.Kill()
	if again, err := p.Wait(); err != nil || again.ExitCode != 0 {
		t.Errorf("second Wait: %+v, %v", again, err)
	}
}

func TestPiped_ExitStatusIsNotAnError(t *testing.T) {
	p := startPiped(t, context.Background(), &Exec{}, sh(`echo 0123456789 >&2; exit 3`))
	r, err := p.Wait()
	if err != nil || r.ExitCode != 3 || string(r.Stderr) != "0123456789\n" {
		t.Errorf("result %+v, %v", r, err)
	}
}

// spawning is a program with a child that would outlive it.
func spawning(dir, then string) Cmd {
	c := sh(`sleep 300 & echo $! > child; ` + then)
	c.Dir = dir
	return c
}

func TestPiped_KillKillsTheGroup(t *testing.T) {
	dir := t.TempDir()
	p := startPiped(t, context.Background(), &Exec{}, spawning(dir, "wait"))
	child := readPid(t, filepath.Join(dir, "child"))
	p.Kill()
	r, err := p.Wait()
	if err != nil || r.Signal != syscall.SIGKILL {
		t.Errorf("result %+v, %v", r, err)
	}
	waitGone(t, child, 5*time.Second)
	waitGone(t, p.PID(), 5*time.Second)
}

func TestPiped_AnEndedProgramTakesItsChildren(t *testing.T) {
	dir := t.TempDir()
	p := startPiped(t, context.Background(), &Exec{}, spawning(dir, "exit 0"))
	child := readPid(t, filepath.Join(dir, "child"))
	start := time.Now()
	if r, err := p.Wait(); err != nil || r.ExitCode != 0 {
		t.Errorf("result %+v, %v", r, err)
	}
	// The child holds stderr, which must not hold Wait.
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Wait took %s", d)
	}
	waitGone(t, child, 5*time.Second)
}

func TestPiped_TimeoutAndCancelKill(t *testing.T) {
	dir := t.TempDir()
	c := spawning(dir, "wait")
	c.Timeout = 500 * time.Millisecond
	p := startPiped(t, context.Background(), &Exec{}, c)
	child := readPid(t, filepath.Join(dir, "child"))
	if _, err := p.Wait(); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("after the timeout: %v", err)
	}
	waitGone(t, child, 5*time.Second)

	dir = t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p = startPiped(t, ctx, &Exec{}, spawning(dir, "wait"))
	child = readPid(t, filepath.Join(dir, "child"))
	cancel()
	if _, err := p.Wait(); !errors.Is(err, context.Canceled) {
		t.Errorf("after the cancel: %v", err)
	}
	// The pipes end with the program.
	if _, err := io.ReadAll(p.Out); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Errorf("reading after the end: %v", err)
	}
	waitGone(t, child, 5*time.Second)
}

func TestPiped_HoldsTheHeavyGateUntilWait(t *testing.T) {
	released := 0
	e := &Exec{Heavy: func(context.Context) (func(), error) {
		return func() { released++ }, nil
	}}
	c := sh(`exit 0`)
	c.Heavy = true
	p := startPiped(t, context.Background(), e, c)
	// The program has ended once its output is at EOF.
	if _, err := io.ReadAll(p.Out); err != nil {
		t.Fatal(err)
	}
	if released != 0 {
		t.Fatal("the gate was released before Wait")
	}
	for range 2 {
		if _, err := p.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	if released != 1 {
		t.Errorf("released %d times", released)
	}
}

func TestPiped_RefusesAndReleases(t *testing.T) {
	released := 0
	e := &Exec{Heavy: func(context.Context) (func(), error) {
		return func() { released++ }, nil
	}}
	c := Cmd{Path: filepath.Join(t.TempDir(), "absent"), Dir: t.TempDir(), Timeout: time.Second, Heavy: true}
	if _, err := e.StartPiped(context.Background(), c); err == nil {
		t.Error("an absent program started")
	}
	if released != 1 {
		t.Errorf("released %d times", released)
	}
	if _, err := (&Exec{}).StartPiped(context.Background(), c); !errors.Is(err, ErrNoHeavyGate) {
		t.Errorf("no gate: %v", err)
	}
	if _, err := (&Exec{}).StartPiped(context.Background(), Cmd{Path: "relative", Dir: t.TempDir(), Timeout: time.Second}); err == nil {
		t.Error("a relative path started")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c = sh(`exit 0`)
	c.Dir = t.TempDir()
	if _, err := (&Exec{}).StartPiped(ctx, c); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled context: %v", err)
	}
}

// TestExec_ShortTemp: a TMPDIR near the root, whatever the work folder, gone
// when the program is.
func TestExec_ShortTemp(t *testing.T) {
	c := sh(`echo "$TMPDIR" > where; echo x > "$TMPDIR/file"`)
	c.Dir, c.ShortTemp = t.TempDir(), true
	check := func(how string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(c.Dir, "where"))
		if err != nil {
			t.Fatal(err)
		}
		temp := strings.TrimSpace(string(b))
		if filepath.Dir(temp) != "/tmp" || len(temp) > 30 {
			t.Errorf("%s: TMPDIR is %s", how, temp)
		}
		if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %s is still there: %v", how, temp, err)
		}
	}
	if r, err := (&Exec{}).Run(context.Background(), c); err != nil || r.ExitCode != 0 {
		t.Fatalf("Run: %v, %+v", err, r)
	}
	check("Run")
	p := startPiped(t, context.Background(), &Exec{}, c)
	if r, err := p.Wait(); err != nil || r.ExitCode != 0 {
		t.Fatalf("StartPiped: %v, %+v", err, r)
	}
	check("StartPiped")
}
