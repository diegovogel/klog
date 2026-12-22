package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/store"
)

func TestStartMedia_NeedsTheWorkFolder(t *testing.T) {
	a, err := New(context.Background(), testConfig(t), Options{Migrate: true})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	if _, err := a.StartMedia(context.Background(), MediaOptions{}); err == nil {
		t.Fatal("StartMedia ran without a work folder")
	}
	if _, ok := a.JobHandlers[media.OptimizeJobKind]; ok {
		t.Error("the job was registered")
	}
}

// noRuns is a runner no test expects to be called.
type noRuns struct{ t *testing.T }

func (n noRuns) Run(_ context.Context, c proc.Cmd) (proc.Result, error) {
	n.t.Errorf("ran %s", c.Path)
	return proc.Result{}, errors.New("no runs")
}

// With no program on the search path, the report is a warning naming them,
// nothing runs, and the job is registered anyway: its conversions fail at
// once (media's tests drive that through the worker).
func TestStartMedia_MissingProgramsWarnAndStillRegister(t *testing.T) {
	a, log := serveApp(t)
	defer a.Close(context.Background())
	rep, err := a.StartMedia(context.Background(), MediaOptions{SearchPath: t.TempDir(), Run: noRuns{t}})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Engine != media.EngineNone || !strings.Contains(strings.Join(rep.Missing, ","), "ffmpeg") {
		t.Errorf("report %s", rep)
	}
	h, ok := a.JobHandlers[media.OptimizeJobKind]
	if !ok || h.Timeout != 1200*time.Second || h.Failed == nil {
		t.Fatalf("handler %+v registered %v", h, ok)
	}
	got := log.String()
	if !strings.Contains(got, `"level":"WARN","msg":"Media conversion","report":"image engine: none`) {
		t.Errorf("log %s", got)
	}
	if _, err := a.Data.Stat(a.Tmp + "/convert/probe"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the start-up folder is left: %v", err)
	}
}

// A program found on the search path is run through the given runner; one
// that fails the engine probe leaves no engine, a warning.
func TestStartMedia_ResolvesOnTheSearchPathThroughTheRunner(t *testing.T) {
	a, log := serveApp(t)
	defer a.Close(context.Background())
	bin := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var ran []string
	run := runnerFunc(func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		ran = append(ran, c.Path)
		return proc.Result{ExitCode: 1}, nil
	})
	rep, err := a.StartMedia(context.Background(), MediaOptions{SearchPath: bin, Run: run})
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) == 0 || ran[0] != filepath.Join(bin, "ffmpeg") {
		t.Errorf("ran %q", ran)
	}
	if rep.Engine != media.EngineNone || !strings.Contains(log.String(), `"level":"WARN","msg":"Media conversion"`) {
		t.Errorf("report %s, log %s", rep, log.String())
	}
}

type runnerFunc func(context.Context, proc.Cmd) (proc.Result, error)

func (f runnerFunc) Run(ctx context.Context, c proc.Cmd) (proc.Result, error) { return f(ctx, c) }

// The heavy gate is the exclusive data/heavy.lock: it waits while another
// process (here, another open of the file) holds it, even shared, and
// while it is held no one else gets it, even shared.
func TestHeavyGate_IsTheDataFolderLock(t *testing.T) {
	a, _ := serveApp(t)
	defer a.Close(context.Background())
	release, ok, err := config.TryFlock(a.Data, config.HeavyLock, true)
	if err != nil || !ok {
		t.Fatalf("taking the lock: %v %v", ok, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
	defer cancel()
	if _, err := a.heavyGate(ctx); err == nil {
		t.Fatal("the gate opened while another holder had the lock")
	}
	release()
	r, err := a.heavyGate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if other, ok, err := config.TryFlock(a.Data, config.HeavyLock, true); err != nil || ok {
		if ok {
			other()
		}
		t.Errorf("another holder took the lock while the gate held it: %v %v", ok, err)
	}
	r()
}

// fakeConv fails every conversion with err.
type fakeConv struct{ err error }

func (f fakeConv) Image(context.Context, string, string) (media.ImageResult, error) {
	return media.ImageResult{}, f.err
}

func (f fakeConv) Video(context.Context, string, string, string) (media.VideoResult, error) {
	return media.VideoResult{}, f.err
}

// The handler fails a job at once for a missing program, a payload that
// names no row or a filename that cannot name a converted file (one
// attempt, the row marked failed), and lets any other failure be tried
// again.
func TestRegisterMediaJobs_PermanentFailures(t *testing.T) {
	for name, c := range map[string]struct {
		convErr   error
		payload   string
		filename  string
		permanent bool
	}{
		"filename not a plain name": {payload: `{"media_id":1}`, filename: "naïve", permanent: true},
		"missing program":           {convErr: fmt.Errorf("converting: %w", media.ErrToolMissing), payload: `{"media_id":1}`, permanent: true},
		"no media_id":               {payload: `{"id":1}`, permanent: true},
		"payload not JSON":          {payload: `media 1`, permanent: true},
		"a failed decoding":         {convErr: errors.New("ffmpeg failed with exit code 1"), payload: `{"media_id":1}`},
	} {
		t.Run(name, func(t *testing.T) {
			a, _ := serveApp(t)
			defer a.Close(context.Background())
			a.RegisterMediaJobs(fakeConv{c.convErr})
			ctx := context.Background()
			var jobID int64
			err := a.Store.Write(ctx, func(tx *store.Tx) error {
				for _, q := range []string{
					`INSERT INTO users (name, email, password) VALUES ('a', 'a@example.test', 'x')`,
					`INSERT INTO memories (user_id, memory_date) VALUES (1, '2026-01-01 00:00:00')`,
				} {
					if _, err := tx.ExecContext(ctx, q); err != nil {
						return err
					}
				}
				filename := "f"
				if c.filename != "" {
					filename = c.filename
				}
				_, err := store.AddMedia(ctx, tx, store.NewMedia{MediableType: store.MediableMemory, MediableID: 1, Filename: filename,
					OriginalFilename: "p.heic", MimeType: "image/heic", Size: 1, Path: "uploads/2026/01/f.heic",
					Type: store.MediaImage, Status: store.ProcessingPending}, a.Clock.Now())
				if err != nil {
					return err
				}
				if err := store.EnqueueJob(ctx, tx, media.OptimizeJobKind, c.payload, 2, a.Clock.Now()); err != nil {
					return err
				}
				return tx.QueryRowContext(ctx, `SELECT max(id) FROM jobs`).Scan(&jobID)
			})
			if err != nil {
				t.Fatal(err)
			}
			if ran, err := a.Worker().RunOnce(ctx); !ran || err != nil {
				t.Fatalf("ran %v: %v", ran, err)
			}
			j := readJob(t, a.Store, jobID)
			want := store.JobQueued
			if c.permanent {
				want = store.JobFailed
			}
			if j.State != want || j.Attempts != 1 {
				t.Errorf("job %s after %d attempts, want %s after 1", j.State, j.Attempts, want)
			}
			m, _, err := store.MediaByID(ctx, a.Store.Read(), 1)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := store.ProcessingProcessing
			switch {
			case c.convErr == nil && c.filename == "":
				wantStatus = store.ProcessingPending
			case c.permanent:
				wantStatus = store.ProcessingFailed
			}
			if m.ProcessingStatus != wantStatus {
				t.Errorf("media %s, want %s", m.ProcessingStatus, wantStatus)
			}
		})
	}
}
