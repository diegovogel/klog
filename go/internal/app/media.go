package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/store"
)

// OptimizeMediaJob is the kind of the job memories.Create and the
// importer queue for a media row that needs converting (OptimizeMedia).
const OptimizeMediaJob = "optimize_media"

// OptimizeMediaTimeout is OptimizeMedia's $timeout: one attempt, a whole
// conversion, may take this long.
const OptimizeMediaTimeout = 1200 * time.Second

// MediaOptions are how the server finds and runs the conversion programs.
type MediaOptions struct {
	// SearchPath is the PATH the programs are looked up in (the server
	// process's): KLOG_FFMPEG_PATH and KLOG_FFPROBE_PATH when they are
	// bare names, the libheif tools and, on Linux, prlimit.
	SearchPath string
	// Run replaces the runner (tests). Nil: proc.Exec, with the programs'
	// output size bounded through prlimit and one heavy program at a time
	// across the data folder's processes (data/heavy.lock).
	Run proc.Runner
}

// MediaReportMsg is the message of StartMedia's one record, the engine
// report (the parity harness knows it as a start-up record).
const MediaReportMsg = "Media conversion"

// StartMedia builds the converter, which checks what the installed
// programs can decode (the engine report, logged at info, or at warning
// when a program is missing or no image engine works), and registers the
// optimize_media job over it. It needs the app's work folder
// (Options.Tmp): conversions run under tmp/<pid>/convert/. A missing
// program is not an error: the jobs that need it fail at once. The error
// is for a work folder or configuration the converter cannot use.
func (a *App) StartMedia(ctx context.Context, o MediaOptions) (media.EngineReport, error) {
	if a.Tmp == "" {
		return media.EngineReport{}, errors.New("app: media conversions need the app's work folder (Options.Tmp)")
	}
	tools := media.ResolveTools(a.Config.Media.FFmpegPath, a.Config.Media.FFprobePath, o.SearchPath)
	run := o.Run
	if run == nil {
		run = &proc.Exec{Prlimit: tools.Prlimit, Heavy: a.heavyGate}
	}
	probe := a.convertDir() + "/probe"
	if err := a.Data.MkdirAll(probe, 0o700); err != nil {
		return media.EngineReport{}, fmt.Errorf("app: the converter's work folder: %w", err)
	}
	defer func() {
		if err := a.Data.RemoveAll(probe); err != nil {
			a.Logger.Warn("The converter's start-up folder could not be removed", "folder", probe, "error", err.Error())
		}
	}()
	conv, rep, err := media.NewConverter(ctx, media.ConverterConfig{
		Tools: tools, Run: run, Limits: media.LimitsFromConfig(a.Config.Media),
		Root: a.Data, DataDir: a.Config.DataDir, WorkDir: probe,
	})
	if err != nil {
		return rep, err
	}
	level := slog.LevelInfo
	if len(rep.Missing) > 0 || rep.Engine == media.EngineNone {
		level = slog.LevelWarn
	}
	a.Logger.LogAttrs(ctx, level, MediaReportMsg, slog.String("report", rep.String()))
	a.RegisterMediaJobs(conv)
	return rep, nil
}

// heavyGate holds data/heavy.lock while a heavy program runs: one at a
// time across every process on the data folder (architecture 9.1).
func (a *App) heavyGate(ctx context.Context) (func(), error) {
	return config.Flock(ctx, a.Data, config.HeavyLock, false, config.LockRetry)
}

// convertDir holds the conversions' work folders.
func (a *App) convertDir() string { return a.Tmp + "/convert" }

// Optimizer is the optimize_media job over conv and the app's database,
// data folder, clock, logger and removals. Its work folders go under
// tmp/<pid>/convert/ (Options.Tmp).
func (a *App) Optimizer(conv media.Conversions) *media.Optimizer {
	return &media.Optimizer{
		DB: a.Store, Data: a.Data, Conv: conv, Now: a.Clock.Now, Logger: a.Logger,
		Removals: a.Removals, WorkDir: a.convertDir(),
	}
}

// RegisterMediaJobs registers the optimize_media handler over conv (tests:
// a fake): a missing program, a payload that names no row or a filename
// that cannot name a converted file fails the job at once, any other
// failure is tried again while attempts remain, and the last failure
// marks the row failed.
func (a *App) RegisterMediaJobs(conv media.Conversions) {
	o := a.Optimizer(conv)
	a.JobHandlers[OptimizeMediaJob] = jobs.Handler{
		Run: func(ctx context.Context, j jobs.Job) error {
			err := o.Run(ctx, j.ID, j.Payload)
			if errors.Is(err, media.ErrToolMissing) || errors.Is(err, media.ErrBadJob) || errors.Is(err, media.ErrUnconvertible) {
				return jobs.Permanent(err)
			}
			return err
		},
		Failed: func(ctx context.Context, tx *store.Tx, j jobs.Job, _ error) error {
			return o.Failed(ctx, tx, j.Payload)
		},
		Timeout: OptimizeMediaTimeout,
	}
}
