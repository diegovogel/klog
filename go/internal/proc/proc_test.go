package proc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// sh runs a shell script in a fresh work folder.
func sh(script string) Cmd {
	return Cmd{Path: "/bin/sh", Args: []string{"-c", script}, Timeout: 10 * time.Second, MaxStdout: 1 << 16, MaxStderr: 1 << 16}
}

func run(t *testing.T, e *Exec, c Cmd) (Result, error) {
	t.Helper()
	if c.Dir == "" {
		c.Dir = t.TempDir()
	}
	return e.Run(context.Background(), c)
}

// alive reports whether pid is a live process. A zombie counts as gone: in
// a container the test binary can be PID 1, which never reaps orphans.
func alive(pid int) bool {
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return false
		}
		i := bytes.LastIndexByte(b, ')')
		return i < 0 || i+2 >= len(b) || b[i+2] != 'Z'
	}
	return syscall.Kill(pid, 0) == nil
}

// waitGone fails the test unless pid is gone within d.
func waitGone(t *testing.T, pid int, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if !alive(pid) {
			return
		}
	}
	t.Errorf("process %d still runs %s later", pid, d)
}

// readPid waits for a script to write its pid file and returns the pid; the
// process is killed at the end of the test whatever happens.
func readPid(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if err != nil || !bytes.HasSuffix(b, []byte("\n")) {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatalf("pid file %s holds %q", path, b)
		}
		t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		return pid
	}
	t.Fatalf("no pid in %s", path)
	return 0
}

func TestExec_EnvFromScratch(t *testing.T) {
	t.Setenv("PROC_TEST_LEAK", "must not reach the child")
	for _, c := range []struct {
		name string
		exec Exec
		path string
	}{
		{"default PATH", Exec{}, DefaultPath},
		{"configured PATH", Exec{Path: "/opt/tools/bin:/usr/bin"}, "/opt/tools/bin:/usr/bin"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r, err := run(t, &c.exec, Cmd{Path: "/usr/bin/env", Dir: dir, Timeout: 10 * time.Second, MaxStdout: 1 << 16})
			if err != nil || r.ExitCode != 0 {
				t.Fatalf("env: %v, exit %d, stderr %q", err, r.ExitCode, r.Stderr)
			}
			got := strings.Split(strings.TrimSuffix(string(r.Stdout), "\n"), "\n")
			want := []string{"HOME=" + dir, "LANG=C.UTF-8", "PATH=" + c.path, "TMPDIR=" + dir}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("child environment\n got %q\nwant %q", got, want)
			}
		})
	}
}

func TestExec_RunsInDir(t *testing.T) {
	dir := t.TempDir()
	r, err := run(t, &Exec{}, Cmd{Path: "/bin/pwd", Args: []string{"-P"}, Dir: dir, Timeout: 10 * time.Second, MaxStdout: 4096})
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(r.Stdout)); got != real {
		t.Errorf("work folder %q, want %q", got, real)
	}
}

func TestExec_StdinIsNull(t *testing.T) {
	// The null device is a character device that reads as empty: a pipe
	// left open would fail the test, or hang cat until the timeout.
	r, err := run(t, &Exec{}, sh(`test -c /dev/fd/0 || exit 7; cat; echo ok`))
	if err != nil || r.ExitCode != 0 || string(r.Stdout) != "ok\n" {
		t.Errorf("stdin: %v, exit %d, stdout %q", err, r.ExitCode, r.Stdout)
	}
}

func TestExec_ExitStatusIsNotAnError(t *testing.T) {
	r, err := run(t, &Exec{}, sh(`echo out; echo err >&2; exit 3`))
	if err != nil || r.ExitCode != 3 || r.Signal != 0 || string(r.Stdout) != "out\n" || string(r.Stderr) != "err\n" {
		t.Errorf("exit 3: %v, %+v", err, r)
	}
	r, err = run(t, &Exec{}, sh(`kill -TERM $$`))
	if err != nil || r.ExitCode != -1 || r.Signal != syscall.SIGTERM {
		t.Errorf("own SIGTERM: %v, %+v", err, r)
	}
}

func TestExec_TimeoutKillsGroup(t *testing.T) {
	dir := t.TempDir()
	c := sh(`sleep 300 & echo $! > grandchild; echo $$ > child; wait`)
	c.Dir, c.Timeout = dir, 500*time.Millisecond
	start := time.Now()
	r, err := (&Exec{}).Run(context.Background(), c)
	took := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out after 500ms") {
		t.Errorf("error %v, want a timeout wrapping context.DeadlineExceeded", err)
	}
	if r.Signal != syscall.SIGKILL || r.ExitCode != -1 {
		t.Errorf("result %+v, want the shell killed by SIGKILL", r)
	}
	if took > 3*time.Second {
		t.Errorf("Run returned %s after the start, want soon after the 500ms timeout", took)
	}
	waitGone(t, readPid(t, filepath.Join(dir, "child")), 5*time.Second)
	waitGone(t, readPid(t, filepath.Join(dir, "grandchild")), 5*time.Second)
}

func TestExec_CancelKillsGroup(t *testing.T) {
	dir := t.TempDir()
	c := sh(`sleep 300 & echo $! > grandchild; wait`)
	c.Dir = dir
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := (&Exec{}).Run(ctx, c)
		done <- err
	}()
	pid := readPid(t, filepath.Join(dir, "grandchild"))
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "stopped") {
			t.Errorf("error %v, want one wrapping context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the cancel")
	}
	waitGone(t, pid, 5*time.Second)
}

func TestExec_StderrTailKept(t *testing.T) {
	c := sh(`i=0; while [ $i -lt 1000 ]; do echo "line $i" >&2; i=$((i+1)); done`)
	c.MaxStderr = 64
	r, err := run(t, &Exec{}, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Stderr) != 64 || !strings.HasSuffix(string(r.Stderr), "line 998\nline 999\n") {
		t.Errorf("stderr tail %q (%d bytes), want the last 64 bytes", r.Stderr, len(r.Stderr))
	}
	if r.Truncated {
		t.Error("a cut stderr reported as a truncated stdout")
	}

	c.MaxStderr = 0
	if r, _ := run(t, &Exec{}, c); len(r.Stderr) != 0 {
		t.Errorf("MaxStderr 0 kept %d bytes", len(r.Stderr))
	}
}

func TestTailBuffer_Writes(t *testing.T) {
	b := &tailBuffer{max: 5}
	for _, w := range []string{"ab", "cd", "efg", "", "h", "0123456789", "x"} {
		_, _ = b.Write([]byte(w))
	}
	if got := string(b.bytes()); got != "6789x" {
		t.Errorf("tail %q, want 6789x", got)
	}
}

func TestExec_StdoutCapReported(t *testing.T) {
	for _, c := range []struct {
		max       int64
		want      string
		truncated bool
	}{
		{10, "0123456789", true},
		{16, "0123456789abcdef", false},
		{17, "0123456789abcdef", false},
		{0, "", true},
	} {
		cmd := sh(`printf %s 0123456789abcd; printf %s ef`)
		cmd.MaxStdout = c.max
		r, err := run(t, &Exec{}, cmd)
		if err != nil {
			t.Fatal(err)
		}
		if string(r.Stdout) != c.want || r.Truncated != c.truncated {
			t.Errorf("MaxStdout %d: stdout %q truncated %v, want %q %v", c.max, r.Stdout, r.Truncated, c.want, c.truncated)
		}
	}
}

func TestExec_HeavyGateSerializes(t *testing.T) {
	gate := make(chan struct{}, 1)
	var takes atomic.Int32
	e := &Exec{Heavy: func(ctx context.Context) (func(), error) {
		select {
		case gate <- struct{}{}:
			takes.Add(1)
			return func() { <-gate }, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}

	// Each run holds a folder for 200ms: two at once would find it taken.
	dir := t.TempDir()
	c := sh(`mkdir held || exit 3; sleep 0.2; rmdir held`)
	c.Dir, c.Heavy = dir, true
	// A bounded wait, so a gate that is never released fails the test
	// instead of hanging it.
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer waitCancel()
	var wg sync.WaitGroup
	results := make([]Result, 4)
	errs := make([]error, 4)
	for i := range results {
		wg.Go(func() { results[i], errs[i] = e.Run(waitCtx, c) })
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || results[i].ExitCode != 0 {
			t.Errorf("heavy run %d: %v, exit %d (3: ran beside another)", i, errs[i], results[i].ExitCode)
		}
	}
	if takes.Load() != 4 {
		t.Errorf("gate taken %d times, want 4", takes.Load())
	}
	if len(gate) != 0 {
		t.Fatal("the gate is still held after every run ended")
	}

	c.Heavy = false
	if _, err := e.Run(context.Background(), c); err != nil || takes.Load() != 4 {
		t.Errorf("a light run: %v, gate taken %d times, want it untouched", err, takes.Load())
	}

	// A run that fails or times out still releases the gate.
	c.Heavy, c.Args, c.Timeout = true, []string{"-c", "sleep 5"}, 100*time.Millisecond
	if _, err := e.Run(waitCtx, c); !errors.Is(err, context.DeadlineExceeded) || len(gate) != 0 {
		t.Fatalf("timed-out heavy run: %v, gate held %d", err, len(gate))
	}

	// While another holds the gate, a heavy run waits and starts nothing.
	gate <- struct{}{}
	c.Args, c.Timeout = []string{"-c", "touch ran"}, 10*time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := e.Run(ctx, c); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "heavy gate") {
		t.Errorf("run behind a held gate: %v, want the gate's wait error", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("the program ran without the gate")
	}

	if _, err := run(t, &Exec{}, c); !errors.Is(err, ErrNoHeavyGate) {
		t.Errorf("heavy run with no gate: %v, want ErrNoHeavyGate", err)
	}

	noRelease := &Exec{Heavy: func(context.Context) (func(), error) { return nil, nil }}
	if _, err := noRelease.Run(context.Background(), c); err == nil || !strings.Contains(err.Error(), "no release") {
		t.Errorf("heavy gate with no release: %v, want a refusal", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("the program ran behind a gate with no release")
	}
}

func TestExec_RefusesBadCmd(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name string
		cmd  Cmd
		want string
	}{
		{"relative program", Cmd{Path: "sh", Dir: dir, Timeout: time.Second}, "not absolute"},
		{"no work folder", Cmd{Path: "/bin/sh", Timeout: time.Second}, "work folder"},
		{"relative work folder", Cmd{Path: "/bin/sh", Dir: "tmp", Timeout: time.Second}, "work folder"},
		{"no timeout", Cmd{Path: "/bin/sh", Dir: dir}, "no timeout"},
		{"missing program", Cmd{Path: "/nonexistent/klog-tool", Dir: dir, Timeout: time.Second}, "starting /nonexistent/klog-tool"},
		{"missing work folder", Cmd{Path: "/bin/sh", Dir: filepath.Join(dir, "gone"), Timeout: time.Second}, "starting /bin/sh"},
	} {
		if _, err := (&Exec{}).Run(context.Background(), c.cmd); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error containing %q", c.name, err, c.want)
		}
	}

	c := Cmd{Path: "/bin/echo", Dir: dir, Timeout: time.Second, FSize: 1 << 20}
	if _, err := (&Exec{Prlimit: "prlimit"}).Run(context.Background(), c); err == nil || !strings.Contains(err.Error(), `prlimit path "prlimit"`) {
		t.Errorf("relative prlimit: %v, want a refusal", err)
	}
	if _, err := (&Exec{Prlimit: "/nonexistent/prlimit"}).Run(context.Background(), c); err == nil || !strings.Contains(err.Error(), "starting /nonexistent/prlimit") {
		t.Errorf("missing prlimit: %v, want an error naming prlimit", err)
	}
}

func TestExec_ContextDoneBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := sh(`touch ran`)
	c.Dir = t.TempDir()
	if _, err := (&Exec{}).Run(ctx, c); !errors.Is(err, context.Canceled) {
		t.Errorf("Run with a done context: %v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(c.Dir, "ran")); err == nil {
		t.Error("the program ran")
	}
}

func TestExec_PrlimitWrapsWhenFSizeSet(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "prlimit")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		prlimit string
		fsize   int64
		want    string
	}{
		{"wrapped", fake, 1 << 20, "--fsize=1048576\n--\n/bin/echo\na b\n-c\n"},
		{"no size", fake, 0, "a b -c\n"},
		{"no prlimit (macOS)", "", 1 << 20, "a b -c\n"},
	} {
		r, err := run(t, &Exec{Prlimit: c.prlimit}, Cmd{Path: "/bin/echo", Args: []string{"a b", "-c"}, Dir: dir, Timeout: 10 * time.Second, MaxStdout: 4096, FSize: c.fsize})
		if err != nil || string(r.Stdout) != c.want {
			t.Errorf("%s: %v, stdout %q, want %q", c.name, err, r.Stdout, c.want)
		}
	}
}

func TestExec_OutputLeftOpenReported(t *testing.T) {
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 200 * time.Millisecond
	dir := t.TempDir()
	c := sh(`sleep 30 & echo $! > grandchild; exit 0`)
	c.Dir = dir
	r, err := (&Exec{}).Run(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "output stayed open") || r.ExitCode != 0 {
		t.Errorf("leader exited, grandchild holds stdout: %v, %+v", err, r)
	}
	_ = readPid(t, filepath.Join(dir, "grandchild"))
}

func TestResolve_SearchPath(t *testing.T) {
	dir := t.TempDir()
	bin, other := filepath.Join(dir, "bin"), filepath.Join(dir, "other")
	for _, d := range []string{bin, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bin, "tool"), 0o700)
	write(filepath.Join(other, "tool"), 0o700)
	write(filepath.Join(bin, "plain"), 0o600)
	write(filepath.Join(other, "plain"), 0o700)
	if err := os.Mkdir(filepath.Join(bin, "folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "tool"), filepath.Join(bin, "link")); err != nil {
		t.Fatal(err)
	}
	// A relative entry is never searched, even when it would match from
	// the test's working folder.
	t.Chdir(dir)
	search := strings.Join([]string{"", "bin", bin, other}, string(filepath.ListSeparator))

	for _, c := range []struct {
		name, want string
	}{
		{"tool", filepath.Join(bin, "tool")},
		{"plain", filepath.Join(other, "plain")},
		{"link", filepath.Join(bin, "link")},
		{filepath.Join(other, "tool"), filepath.Join(other, "tool")},
	} {
		if got, err := Resolve(c.name, search); err != nil || got != c.want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	for _, name := range []string{"missing", "folder", "", "bin/tool", "./tool", filepath.Join(bin, "plain"), filepath.Join(bin, "folder"), filepath.Join(bin, "missing")} {
		if got, err := Resolve(name, search); !errors.Is(err, ErrNotFound) {
			t.Errorf("Resolve(%q) = %q, %v; want ErrNotFound", name, got, err)
		}
	}
	if got, err := Resolve("tool", "bin"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Resolve with only a relative entry = %q, %v", got, err)
	}
}
