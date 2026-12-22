package proc

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestRemoveShortTemps: only a gone process's, which the name says.
func TestRemoveShortTemps(t *testing.T) {
	gone := exec.Command("/usr/bin/true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	folder := func(pid int) string {
		dir, remove, err := tempFor(Cmd{ShortTemp: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(remove)
		if !strings.HasPrefix(dir, "/tmp/klog-"+strconv.Itoa(os.Getpid())+"-") {
			t.Fatalf("the temporary folder %q does not say whose it is", dir)
		}
		// Renamed to pid's.
		renamed := filepath.Join("/tmp", "klog-"+strconv.Itoa(pid)+"-test-"+strconv.Itoa(os.Getpid()))
		if err := os.Rename(dir, renamed); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(renamed) })
		if err := os.WriteFile(filepath.Join(renamed, "left"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return renamed
	}
	dead, live := folder(gone.Process.Pid), folder(os.Getppid())
	RemoveShortTemps(gone.Process.Pid)
	RemoveShortTemps(os.Getppid())
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Errorf("a gone process's folder: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("a running process's folder: %v", err)
	}
}
