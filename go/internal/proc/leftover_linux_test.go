package proc

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// startAs runs a copy of program under name, in its own process group as
// klog's programs are, and returns its pid.
func startAs(t *testing.T, bin, name, program string, args ...string) *exec.Cmd {
	t.Helper()
	path := filepath.Join(bin, name)
	if _, err := os.Stat(path); err != nil {
		src, err := os.Open(program)
		if err != nil {
			t.Fatal(err)
		}
		defer src.Close()
		dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(dst, src); err != nil {
			t.Fatal(err)
		}
		if err := dst.Close(); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	return cmd
}

func TestKillUsing_KillsKlogsProgramsInTheFolderOnly(t *testing.T) {
	bin, stale, other := t.TempDir(), t.TempDir(), t.TempDir()
	for _, d := range []string{stale, other} {
		if err := os.WriteFile(filepath.Join(d, "out"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shell := requireLinuxTool(t, "dash")
	// The shell waits on a child, so its group has a member with no path in
	// its command line.
	const script = `sleep 300 & echo $! > "$1.child"; wait`
	orphan := startAs(t, bin, "ffmpeg", shell, "-c", script, "x", stale+"/out")
	child := readPid(t, stale+"/out.child")
	// A comm longer than the kernel keeps.
	long := startAs(t, bin, "chrome-headless-shell", shell, "-c", "sleep 300; :", "x", "--user-data-dir="+stale+"/profile")
	named := startAs(t, bin, "my-browser", shell, "-c", "sleep 300; :", "x", stale+"/out")
	// An operator looking at a file in the folder is not klog's.
	tail := startAs(t, bin, "tail", requireLinuxTool(t, "tail"), "-f", stale+"/out")
	elsewhere := startAs(t, bin, "ffmpeg", shell, "-c", "sleep 300; :", "x", other+"/out")
	time.Sleep(200 * time.Millisecond)

	n, err := KillUsing(stale, "my-browser")
	if err != nil || n != 3 {
		t.Errorf("killed %d, %v, want 3", n, err)
	}
	for _, c := range []*exec.Cmd{orphan, long, named} {
		waitGone(t, c.Process.Pid, time.Second)
	}
	waitGone(t, child, 5*time.Second)
	for name, c := range map[string]*exec.Cmd{"tail": tail, "another folder's": elsewhere} {
		if !alive(c.Process.Pid) {
			t.Errorf("the %s process was killed", name)
		}
	}
	// Nothing is left, and this process is never counted.
	if n, err := KillUsing(stale, "my-browser"); n != 0 || err != nil {
		t.Errorf("second scan: %d, %v", n, err)
	}
}

func TestKillUsing_RefusesAFolderThatIsNotOne(t *testing.T) {
	for _, dir := range []string{"", "tmp/1", "/", "//"} {
		if n, err := KillUsing(dir); err == nil || n != 0 {
			t.Errorf("KillUsing(%q) = %d, %v", dir, n, err)
		}
	}
}
