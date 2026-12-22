package app

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// leftRunning starts a program a stopped klog left: named as one klog runs,
// in its own process group, using a file in dir. ended is closed when it
// exits.
func leftRunning(t *testing.T, name, dir string) (ended chan struct{}) {
	t.Helper()
	program := filepath.Join(t.TempDir(), name)
	src, err := os.Open("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(program, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "-c", "sleep 300; :", "x", filepath.Join(dir, "out"))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-ended
	})
	// Its command line is its own only once it has been executed.
	time.Sleep(200 * time.Millisecond)
	return ended
}

func gone(t *testing.T, ended chan struct{}) {
	t.Helper()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the program still runs")
	}
}

// TestTmp_SweepStopsProgramsLeftRunning: what a stopped process left using
// its work folder is killed before the folder is removed, and so is what
// uses the folder of a pid that is reused. A live owner's programs are left.
func TestTmp_SweepStopsProgramsLeftRunning(t *testing.T) {
	cfg := testConfig(t)
	cfg.Media.FFmpegPath = "/opt/own/my-ffmpeg"
	root := dataRoot(t, cfg.DataDir)
	stale := filepath.Join(cfg.DataDir, "tmp", "4545")
	live := filepath.Join(cfg.DataDir, "tmp", "4646")
	for _, dir := range []string{"tmp/4545", "tmp/4646"} {
		leave(t, root, dir)
	}
	if err := root.WriteFile("tmp/4545/owner.lock", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, lock, err := takeTmp(root, 4646, bytes.NewReader(make([]byte, 64)), &leftovers{})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	a := newTmpApp(t, cfg, true)

	orphan := leftRunning(t, "my-ffmpeg", stale)
	working := leftRunning(t, "ffmpeg", live)
	rep := a.SweepTmp()
	if rep.Killed != 1 || len(rep.Errors) != 0 {
		t.Errorf("the sweep: %+v", rep)
	}
	gone(t, orphan)
	select {
	case <-working:
		t.Error("a live owner's program was killed")
	default:
	}

	// The same pid taken again, its old program still running.
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	left := &leftovers{}
	_, again, err := takeTmp(root, 4646, bytes.NewReader(nil), left)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	gone(t, working)
	if left.killed != 1 || len(left.errs) != 0 {
		t.Errorf("takeTmp: %+v", left)
	}
}
