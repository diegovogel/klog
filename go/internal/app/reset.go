package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/seed"
	"github.com/diegovogel/klog/internal/store"
)

// DemoResetMsg is the info record of a reset that finished. The parity
// harness allows it in an otherwise quiet log.
const DemoResetMsg = "Demo reset complete"

// demoResetSkipped is an automatic reset refusing data it did not make
// (D138). PHP's schedule and deploy script wipe it.
const demoResetSkipped = "Demo reset skipped: the database has users but no demo account. Run klog demo reset to wipe it."

var (
	// ErrNotDemo is a reset outside demo mode, where it would delete a
	// family's memories.
	ErrNotDemo = errors.New("app: a demo reset runs only in demo mode")
	// ErrResetRunning is a second reset during the first.
	ErrResetRunning = errors.New("app: a demo reset is already running")
)

const (
	// resetWait is how long a reset waits for the running writes, and for
	// the running job to stop.
	resetWait = 30 * time.Second
	// resetWrite bounds the transaction that replaces the rows.
	resetWrite = 2 * time.Minute
)

// DemoEnabled reports whether cfg is a demo server's, for a command that
// must know before it opens anything.
func DemoEnabled(cfg *config.Config) bool { return demo.New(cfg.Demo).On() }

// ResetOptions say who asked for a reset.
type ResetOptions struct {
	// Automatic is a reset nobody typed (at start, on the schedule). It
	// wipes only an empty database or one with the demo account (D138).
	Automatic bool
	// Step, when set, is told each step as it starts, in demo:reset's words.
	Step func(line string)
}

// SeedDeps are what the seeders work with. PlaceDemo needs Options.Tmp.
func (a *App) SeedDeps() seed.Deps {
	return seed.Deps{Data: a.Data, Tmp: a.Tmp, Now: a.Clock.Now, Rand: a.Rand, Hash: a.Auth.HashPassword}
}

// ResetDemo is demo:reset: it deletes every memory, account and file and
// writes the demo's again. It needs the app's work folder and the data
// folder's lock. The caller reports a failure.
//
// Writes are held off while it runs: the pipeline's gate and the worker.
// PHP's reset lets what is running finish against the new database (D135).
// A failure after the maintenance marker is written leaves it, as PHP's does
// (D24); one before it changes nothing.
func (a *App) ResetDemo(ctx context.Context, o ResetOptions) (err error) {
	if !a.Demo.On() {
		return ErrNotDemo
	}
	if !a.resetMu.TryLock() {
		return ErrResetRunning
	}
	defer a.resetMu.Unlock()
	step := o.Step
	if step == nil {
		step = func(string) {}
	}
	email, password := a.Demo.LoginAccount()
	if o.Automatic {
		ours, err := a.demoOwnsData(ctx, email)
		if err != nil {
			return err
		}
		if !ours {
			a.Logger.LogAttrs(ctx, slog.LevelError, demoResetSkipped, slog.String("task", "demo reset"))
			return nil
		}
	}

	// Slow, and needs nothing closed.
	d := a.SeedDeps()
	hashes, err := seed.HashDemo(ctx, d, password)
	if err != nil {
		return err
	}
	// Waits for a `klog backup --media` before anything is closed, and keeps
	// one from starting until the files and rows agree again.
	release, err := a.Removals.Lock(ctx)
	if err != nil {
		return err
	}
	release = sync.OnceFunc(release)
	defer release()

	closing, cancel := context.WithTimeout(ctx, resetWait)
	err = a.Gate.Close(closing)
	cancel()
	defer a.Gate.Open()
	if err != nil && ctx.Err() == nil {
		a.Logger.Warn("Requests are still writing; the demo reset goes on", "waited", resetWait.String())
	}
	if a.worker != nil {
		pausing, cancel := context.WithTimeout(ctx, resetWait)
		err = a.worker.Pause(pausing)
		cancel()
		defer a.worker.Resume()
		if err != nil {
			return fmt.Errorf("demo reset: %w", err)
		}
	}
	// A stop that arrived while waiting changes nothing.
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := SetMaintenance(a.Data, true); err != nil {
		return fmt.Errorf("demo reset: %w", err)
	}
	step("Application is now in maintenance mode.")
	if err := a.replaceDemo(ctx, d, email, hashes, release, step); err != nil {
		return fmt.Errorf("demo reset aborted at: %w. Leaving the app in maintenance mode.", err)
	}
	if err := SetMaintenance(a.Data, false); err != nil {
		return fmt.Errorf("demo reset: %w", err)
	}
	step("Application is now live.")
	a.Logger.Info(DemoResetMsg)
	return nil
}

// replaceDemo is the part of a reset that maintenance mode covers.
func (a *App) replaceDemo(ctx context.Context, d seed.Deps, email string, hashes seed.Hashes, release func(),
	step func(string)) error {
	step("Clearing demo media…")
	if err := a.Removals.Empty(a.Data); err != nil {
		return err
	}
	now := a.Clock.Now()
	photos, err := seed.PlaceDemo(d, now)
	if err != nil {
		return err
	}
	// The wipe and the seed are one transaction: the database holds the old
	// demo or the new one. The sessions go with the wipe.
	step("Rebuilding database…")
	step("Evicting stale sessions…")
	step("Seeding demo content…")
	if err := a.Store.WriteFor(ctx, resetWrite, func(tx *store.Tx) error {
		if err := seed.WipeAll(tx.Context(), tx); err != nil {
			return err
		}
		return seed.Demo(tx.Context(), tx, seed.DemoInput{Email: email, Hashes: hashes, Photos: photos, Now: now})
	}); err != nil {
		return err
	}
	release()
	step("Rebuilding search index…")
	if err := store.CheckSearchIndex(ctx, a.Store.Read()); err != nil {
		return err
	}
	if err := a.Store.Checkpoint(ctx); err != nil {
		a.Logger.Warn("The database could not be checkpointed after the demo reset", "error", err.Error())
	}
	return nil
}

// demoOwnsData is D138's condition: no accounts yet, or the demo's among
// them.
func (a *App) demoOwnsData(ctx context.Context, email string) (bool, error) {
	if _, ok, err := store.UserByEmail(ctx, a.Store.Read(), email); err != nil || ok {
		return ok, err
	}
	users, err := store.UsersByName(ctx, a.Store.Read())
	return err == nil && len(users) == 0, err
}
