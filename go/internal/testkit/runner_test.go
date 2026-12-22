package testkit_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestRunner_FollowsTheScript(t *testing.T) {
	boom := errors.New("boom")
	r := testkit.NewRunner(t,
		testkit.Step{Path: "/usr/bin/ffprobe", Args: []string{"-v", "error"}, Result: proc.Result{Stdout: []byte("{}")}},
		testkit.Step{Path: "/usr/bin/ffmpeg", Result: proc.Result{ExitCode: 1}, Err: boom},
	)
	r.Expect(testkit.Step{Do: func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
		return proc.Result{ExitCode: 0}, os.WriteFile(filepath.Join(c.Dir, "out.png"), []byte("png"), 0o600)
	}})

	ctx := context.Background()
	res, err := r.Run(ctx, proc.Cmd{Path: "/usr/bin/ffprobe", Args: []string{"-v", "error"}})
	if err != nil || string(res.Stdout) != "{}" {
		t.Errorf("first step: %v %+v", err, res)
	}
	if res, err = r.Run(ctx, proc.Cmd{Path: "/usr/bin/ffmpeg", Args: []string{"anything"}}); !errors.Is(err, boom) || res.ExitCode != 1 {
		t.Errorf("second step: %v %+v", err, res)
	}
	dir := t.TempDir()
	if _, err = r.Run(ctx, proc.Cmd{Path: "/usr/bin/heif-dec", Dir: dir}); err != nil {
		t.Errorf("Do step: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out.png")); err != nil || string(b) != "png" {
		t.Errorf("Do step wrote %q, %v", b, err)
	}
	var paths []string
	for _, c := range r.Calls() {
		paths = append(paths, c.Path)
	}
	if !slices.Equal(paths, []string{"/usr/bin/ffprobe", "/usr/bin/ffmpeg", "/usr/bin/heif-dec"}) {
		t.Errorf("calls %v", paths)
	}
}

func TestRunner_BlockUntilContextDone(t *testing.T) {
	started := make(chan struct{})
	r := testkit.NewRunner(t, testkit.Step{Block: true, Started: started})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var res proc.Result
	var err error
	go func() {
		defer close(done)
		res, err = r.Run(ctx, proc.Cmd{Path: "/usr/bin/ffmpeg"})
	}()
	<-started
	select {
	case <-done:
		t.Fatal("a blocking step returned before its context ended")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	<-done
	if !errors.Is(err, context.Canceled) || res.Signal != syscall.SIGKILL || res.ExitCode != -1 {
		t.Errorf("blocked step: %v %+v, want a killed program and context.Canceled", err, res)
	}
}

func TestRunner_ReportsMismatches(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps []testkit.Step
		run   []proc.Cmd
		want  string
	}{
		{"unexpected", nil, []proc.Cmd{{Path: "/usr/bin/ffmpeg"}}, "unexpected program /usr/bin/ffmpeg"},
		{"wrong path", []testkit.Step{{Path: "/usr/bin/ffprobe"}}, []proc.Cmd{{Path: "/usr/bin/ffmpeg"}}, "want /usr/bin/ffprobe"},
		{"wrong args", []testkit.Step{{Args: []string{"-a"}}}, []proc.Cmd{{Path: "/x", Args: []string{"-b"}}}, `ran /x ["-b"], want  ["-a"]`},
		{"left unused", []testkit.Step{{Path: "/usr/bin/heif-info"}}, nil, "/usr/bin/heif-info [] never ran"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeTB{TB: t}
			r := testkit.NewRunner(f, c.steps...)
			for _, cmd := range c.run {
				if _, err := r.Run(context.Background(), cmd); err == nil {
					t.Error("a mismatched call returned no error")
				}
			}
			f.runCleanups()
			if len(f.errors) != 1 || !strings.Contains(f.errors[0], c.want) {
				t.Errorf("reported %q, want one error containing %q", f.errors, c.want)
			}
		})
	}
}
