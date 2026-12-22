package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/seed"
	"github.com/diegovogel/klog/internal/store"
)

// DemoResetMsg is the info record of a reset that finished. The parity
// harness allows it in an otherwise quiet log.
const DemoResetMsg = "Demo reset complete"

// Why the data folder may not be the demo's (NotTheDemos).
const (
	notDemoAccounts = "the database has an account the demo did not make, a deactivated one or no demo account"
	notDemoFiles    = "the database has no accounts, but media/ or chunks/ holds files, which may be the only copies"
)

// demoResetSkipped is the record of an automatic reset that left such a
// folder alone (D138). PHP's schedule and deploy script wipe it.
func demoResetSkipped(why string) string {
	return "Demo reset skipped, nothing was changed: " + why + ". If this is not a public demo, remove KLOG_DEMO=true " +
		"and restart. On a demo server only, stop the server and run klog demo reset, which deletes everything and " +
		"writes the demo again."
}

// resetMarker is what a reset writes into the maintenance marker, which says
// after one that did not finish that the files without accounts are its own.
const resetMarker = "demo reset"

// writeResetMarker puts resetMarker into the marker. Tests replace it, to
// stand for a full disk.
var writeResetMarker = func(data *os.Root) error {
	return data.WriteFile(config.MaintenanceMarker, []byte(resetMarker), 0o600)
}

var (
	// ErrNotDemo is a reset outside demo mode, where it would delete a
	// family's memories.
	ErrNotDemo = errors.New("app: a demo reset runs only in demo mode")
	// ErrResetRunning is a second reset during the first.
	ErrResetRunning = errors.New("app: a demo reset is already running")
)

// resetWait is how long a reset waits for the running writes, and for the
// running job to stop. Tests shorten it.
var resetWait = 30 * time.Second

// resetWrite bounds the transaction that replaces the rows.
const resetWrite = 2 * time.Minute

// DemoEnabled reports whether cfg is a demo server's, for a command that
// must know before it opens anything.
func DemoEnabled(cfg *config.Config) bool { return demo.New(cfg.Demo).On() }

// ResetOptions say who asked for a reset.
type ResetOptions struct {
	// Automatic is a reset nobody typed (at start, on the schedule). It
	// wipes only what the demo can have made (D138).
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
// A failure after maintenance mode is on leaves it on, as PHP's does (D24);
// one before that changes nothing.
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
		why, err := a.NotTheDemos(ctx)
		if err != nil {
			return err
		}
		if why != "" {
			a.Logger.LogAttrs(ctx, slog.LevelError, demoResetSkipped(why), slog.String("task", "demo reset"))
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
	release, free, err := a.Removals.TryLock()
	if err == nil && !free {
		step("Waiting for a media backup to finish…")
		release, err = a.Removals.Lock(ctx)
	}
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

	if err := config.SetMaintenance(a.Data, true); err != nil {
		return fmt.Errorf("demo reset: %w", err)
	}
	// The text only matters to D138. A full disk refuses it, and the files
	// removed next are what frees the disk, so the reset goes on.
	if err := writeResetMarker(a.Data); err != nil {
		a.Logger.Warn("The maintenance marker's text could not be written; the demo reset goes on", "error", err.Error())
	}
	step("Application is now in maintenance mode.")
	if at, err := a.replaceDemo(ctx, d, email, hashes, release, step); err != nil {
		return fmt.Errorf("demo reset aborted at: %s %w. Leaving the app in maintenance mode.", at, err)
	}
	if err := config.SetMaintenance(a.Data, false); err != nil {
		return fmt.Errorf("demo reset: %w", err)
	}
	step("Application is now live.")
	a.Logger.Info(DemoResetMsg)
	return nil
}

// replaceDemo is the part of a reset that maintenance mode covers. at is the
// step an error stopped it in.
func (a *App) replaceDemo(ctx context.Context, d seed.Deps, email string, hashes seed.Hashes, release func(),
	step func(string)) (at string, err error) {
	begin := func(line string) {
		at = line
		step(line)
	}
	// Before the rows that name them, as PHP: all of it is being deleted, and
	// a full disk has no room for the new photos or the transaction until then.
	begin("Clearing demo media…")
	if err := a.Removals.Empty(a.Data); err != nil {
		return at, err
	}
	now := a.Clock.Now()
	photos, err := seed.PlaceDemo(d, now)
	if err != nil {
		return at, err
	}
	// The wipe and the seed are one transaction: the database holds the old
	// demo or the new one. The sessions go with the wipe. The lines are
	// printed first, since a Write's callback prints nothing.
	const rebuilding, seeding = "Rebuilding database…", "Seeding demo content…"
	step(rebuilding)
	step("Evicting stale sessions…")
	step(seeding)
	at = rebuilding
	if err := a.Store.WriteFor(ctx, resetWrite, func(tx *store.Tx) error {
		if err := seed.WipeAll(tx.Context(), tx); err != nil {
			return err
		}
		at = seeding
		return seed.Demo(tx.Context(), tx, seed.DemoInput{Email: email, Hashes: hashes, Photos: photos, Now: now})
	}); err != nil {
		return at, err
	}
	release()
	begin("Rebuilding search index…")
	if err := store.CheckSearchIndex(ctx, a.Store.Read()); err != nil {
		return at, err
	}
	if err := a.Store.Checkpoint(ctx); err != nil {
		a.Logger.Warn("The database could not be checkpointed after the demo reset", "error", err.Error())
	}
	return "", nil
}

// NotTheDemos is why the data folder may hold more than the demo made, or ""
// (D138): an automatic reset leaves such a folder alone, and a typed one asks
// first. A visitor can neither add an account nor deactivate one. Without
// accounts there may be no files either, unless an unfinished reset left
// them.
func (a *App) NotTheDemos(ctx context.Context) (why string, err error) {
	email, _ := a.Demo.LoginAccount()
	users, err := store.SettingsUsers(ctx, a.Store.Read())
	if err != nil {
		return "", err
	}
	if len(users) == 0 {
		if raw, err := a.Data.ReadFile(config.MaintenanceMarker); err == nil && string(raw) == resetMarker {
			return "", nil
		}
		files, err := holdsFiles(a.Data, media.Folders...)
		if err != nil || !files {
			return "", err
		}
		return notDemoFiles, nil
	}
	demoAccount := false
	for _, u := range users {
		if u.DeactivatedAt.Valid || u.Email != email && u.Email != seed.CoParentEmail(email) {
			return notDemoAccounts, nil
		}
		demoAccount = demoAccount || u.Email == email
	}
	if !demoAccount {
		return notDemoAccounts, nil
	}
	return "", nil
}

// holdsFiles reports whether anything but folders is under dirs in data.
func holdsFiles(data *os.Root, dirs ...string) (found bool, err error) {
	for _, dir := range dirs {
		err := fs.WalkDir(data.FS(), dir, func(_ string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			found = true
			return fs.SkipAll
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return found, nil
}
