package proc

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// requireLinuxTool resolves a tool the Linux-only tests need: a skip on a
// development machine, a failure on CI (testkit.RequireTool's rule; proc's
// tests do not import testkit, whose app will import proc). CI=0 is not CI.
func requireLinuxTool(t *testing.T, name string) string {
	t.Helper()
	p, err := Resolve(name, "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
	if err != nil {
		if ci := os.Getenv("CI"); ci != "" && ci != "0" {
			t.Fatalf("%v (CI must have it)", err)
		}
		t.Skip(err)
	}
	return p
}

// TestExec_FSizeSignalReported: RLIMIT_FSIZE applies to regular files only,
// so dd writes a file (not the captured stdout pipe), and runs as prlimit's
// own process (prlimit execs it), so its signal is the child's, not a
// shell's exit status.
func TestExec_FSizeSignalReported(t *testing.T) {
	prlimit := requireLinuxTool(t, "prlimit")
	dd := requireLinuxTool(t, "dd")
	dir := t.TempDir()
	big := filepath.Join(dir, "big")
	r, err := (&Exec{Prlimit: prlimit}).Run(context.Background(), Cmd{
		Path: dd, Args: []string{"if=/dev/zero", "of=" + big, "bs=65536", "count=64"},
		Dir: dir, Timeout: 30 * time.Second, MaxStderr: 4096, FSize: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Signal != syscall.SIGXFSZ || r.ExitCode != -1 {
		t.Errorf("result %+v (stderr %q), want dd ended by SIGXFSZ", r, r.Stderr)
	}
	if fi, err := os.Stat(big); err != nil || fi.Size() != 1<<20 {
		t.Errorf("written file: %v, want exactly the 1 MiB cap", err)
	}

	// Under the cap the same command succeeds.
	r, err = (&Exec{Prlimit: prlimit}).Run(context.Background(), Cmd{
		Path: dd, Args: []string{"if=/dev/zero", "of=" + big, "bs=65536", "count=8"},
		Dir: dir, Timeout: 30 * time.Second, MaxStderr: 4096, FSize: 1 << 20,
	})
	if err != nil || r.ExitCode != 0 || r.Signal != 0 {
		t.Errorf("under the cap: %v, %+v", err, r)
	}
}

// pdeathsigHelper names the environment variable that turns the test binary
// into TestExec_PdeathsigKillsOrphan's parent process.
const pdeathsigHelper = "PROC_TEST_PDEATHSIG_DIR"

// TestExec_PdeathsigKillsOrphan: a server killed with SIGKILL takes its
// running program with it. The test binary runs itself as the parent, which
// starts a sleeping child in its own process group (so killing the parent's
// group would not reach it), and the test SIGKILLs that parent.
func TestExec_PdeathsigKillsOrphan(t *testing.T) {
	if dir := os.Getenv(pdeathsigHelper); dir != "" {
		_, _ = (&Exec{}).Run(context.Background(), Cmd{
			Path: "/bin/sh", Args: []string{"-c", "echo $$ > child; exec sleep 300"},
			Dir: dir, Timeout: time.Hour,
		})
		return
	}
	dir := t.TempDir()
	parent := exec.Command(os.Args[0], "-test.run=^TestExec_PdeathsigKillsOrphan$")
	parent.Env = append(os.Environ(), pdeathsigHelper+"="+dir)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Process.Kill(); _ = parent.Wait() }()

	child := readPid(t, filepath.Join(dir, "child"))
	if !alive(child) {
		t.Fatal("the child is not running")
	}
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = parent.Wait()
	waitGone(t, child, 5*time.Second)
}
