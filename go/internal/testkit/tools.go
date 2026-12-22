package testkit

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/proc"
)

// RequireTool resolves each named program on the test's PATH and returns
// their absolute paths by name. A tool that is missing, or that cannot run
// (started with no arguments, it is killed by a signal or hangs, as a
// Homebrew tool whose libraries moved dies in dyld with SIGABRT), skips the
// test on a development machine and fails it when CI is set (and not "0",
// as PHP's requireTool reads it): CI installs every tool the real-tool
// tests need, so a skip there would hide a test that never ran. Each tool
// is tried once per PATH for the whole test binary.
func RequireTool(t testing.TB, names ...string) map[string]string {
	t.Helper()
	paths := make(map[string]string, len(names))
	for _, name := range names {
		p, err := cachedTool(t, name, os.Getenv("PATH"))
		if err != nil {
			if ci := os.Getenv("CI"); ci != "" && ci != "0" {
				t.Fatalf("testkit.RequireTool: %v (CI must install it)", err)
			} else {
				t.Skipf("testkit.RequireTool: %v", err)
			}
		}
		paths[name] = p
	}
	return paths
}

type toolCheck struct {
	path string
	err  error
}

var (
	toolsMu sync.Mutex
	tools   = map[[2]string]*toolCheck{}
)

// cachedTool is usableTool, run once per name and search path. The lock is
// held across the run, so concurrent tests wait for one check.
func cachedTool(t testing.TB, name, searchPath string) (string, error) {
	toolsMu.Lock()
	defer toolsMu.Unlock()
	key := [2]string{name, searchPath}
	if c, ok := tools[key]; ok {
		return c.path, c.err
	}
	p, err := usableTool(t, name, searchPath)
	tools[key] = &toolCheck{p, err}
	return p, err
}

// usableTool resolves name in searchPath and runs it once with no
// arguments; any exit status counts as usable, a signal or an error not.
func usableTool(t testing.TB, name, searchPath string) (string, error) {
	p, err := proc.Resolve(name, searchPath)
	if err != nil {
		return "", err
	}
	r, err := (&proc.Exec{}).Run(context.Background(), proc.Cmd{Path: p, Dir: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		return "", fmt.Errorf("%s does not run: %w", p, err)
	}
	if r.Signal != 0 {
		return "", fmt.Errorf("%s does not run: killed by %v", p, r.Signal)
	}
	return p, nil
}
