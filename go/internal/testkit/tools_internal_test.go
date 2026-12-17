package testkit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// skipRecorder records RequireTool's skip or failure instead of ending the
// test, so the test can check which one a missing tool gets.
type skipRecorder struct {
	testing.TB
	skipped, failed string
}

func (r *skipRecorder) Helper() {}
func (r *skipRecorder) Skipf(format string, args ...any) {
	r.skipped = fmt.Sprintf(format, args...)
}
func (r *skipRecorder) Fatalf(format string, args ...any) {
	r.failed = fmt.Sprintf(format, args...)
}

func TestRequireTool_SkipsLocallyFailsOnCI(t *testing.T) {
	dir := t.TempDir()
	write := func(name, script string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("usage-tool", "echo usage >&2; exit 1")
	write("broken-tool", "kill -ABRT $$")
	t.Setenv("PATH", dir)

	for _, c := range []struct {
		name, ci, tool string
		skip, fail     string
	}{
		{"usable", "", "usage-tool", "", ""},
		{"usable on CI", "true", "usage-tool", "", ""},
		{"missing", "", "missing-tool", "program not found", ""},
		{"missing on CI", "true", "missing-tool", "", "program not found"},
		{"broken", "", "broken-tool", "killed by", ""},
		{"broken on CI", "true", "broken-tool", "", "killed by"},
		{"broken with CI=0", "0", "broken-tool", "killed by", ""},
		{"missing with CI=0", "0", "missing-tool", "program not found", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("CI", c.ci)
			r := &skipRecorder{TB: t}
			got := RequireTool(r, c.tool)
			if c.skip == "" && c.fail == "" && got[c.tool] != filepath.Join(dir, c.tool) {
				t.Errorf("paths %v", got)
			}
			if (c.skip == "") != (r.skipped == "") || !strings.Contains(r.skipped, c.skip) {
				t.Errorf("skip %q, want one containing %q", r.skipped, c.skip)
			}
			if (c.fail == "") != (r.failed == "") || !strings.Contains(r.failed, c.fail) {
				t.Errorf("failure %q, want one containing %q", r.failed, c.fail)
			}
		})
	}
}

func TestUsableTool_NotResolved(t *testing.T) {
	if _, err := usableTool(t, "/nonexistent/tool", ""); err == nil {
		t.Error("a missing absolute tool resolved")
	}
	if _, err := usableTool(t, "sh", "/nonexistent-dir"); err == nil {
		t.Error("a tool outside the search path resolved")
	}
}

func TestRequireTool_TriesEachToolOnce(t *testing.T) {
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	if err := os.WriteFile(filepath.Join(dir, "counted-tool"), []byte("#!/bin/sh\necho run >> "+runs+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CI", "")
	for range 3 {
		if got := RequireTool(t, "counted-tool"); got["counted-tool"] != filepath.Join(dir, "counted-tool") {
			t.Fatalf("paths %v", got)
		}
	}
	if b, err := os.ReadFile(runs); err != nil || string(b) != "run\n" {
		t.Errorf("tool runs %q (%v), want exactly one", b, err)
	}
}
