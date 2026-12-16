// Package app is the composition root: it builds the clock, the random
// source, the logger and the store from the configuration and hands them to
// the services (architecture 1). It is the only package that reads the wall
// clock or crypto/rand; everything else takes them from here, so tests
// substitute fixed ones. Phase 3 builds the data layer, the data folder's
// root and the session store; cli serve hands them to web. There is no
// worker or scheduler yet.
package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// Clock is the time source every service uses.
type Clock interface{ Now() time.Time }

// SystemClock is the wall clock, in UTC.
type SystemClock struct{}

func (SystemClock) Now() time.Time { return time.Now().UTC() }

// SystemRandom is the operating system's random source.
var SystemRandom io.Reader = rand.Reader

// Options are what a caller may substitute (tests: a fixed clock, a seeded
// random source, a captured log).
type Options struct {
	Clock  Clock
	Rand   io.Reader
	LogOut io.Writer
	// Migrate applies pending schema files at open (serve, import-laravel).
	Migrate bool
	Driver  *sqlite.Driver
	// Lock takes data/klog.lock for the app's life (serve, architecture
	// 8.1): New fails with config.ErrDataDirInUse, before it opens the
	// database, when another server or an import holds it, and Close
	// releases it last.
	Lock bool
}

// App holds the shared parts.
type App struct {
	Config *config.Config
	Clock  Clock
	Rand   io.Reader
	Logger *slog.Logger
	Store  *store.DB
	// Box seals and opens the 2FA columns (architecture 4.2).
	Box *secret.Box
	// Data is the data folder, opened once (architecture 9.2): the
	// maintenance marker and the request spool under tmp/.
	Data     *os.Root
	Sessions *session.Store
	Demo     demo.Policy
	// lock is data/klog.lock while held (Options.Lock).
	lock *os.File
}

// spoolDir is where requests spool file parts, one folder per request
// (web's spool.go writes tmp/http/<request id>/).
const spoolDir = "tmp/http"

// defaultMaxUploadSize is config/klog.php's max_file_size default outside
// demo mode: 500 MB.
const defaultMaxUploadSize = 500 * 1024 * 1024

// Resolve is cfg with the defaults config leaves to app filled in: an unset
// KLOG_UPLOAD_MAX_FILE_SIZE becomes demo.Policy.MaxUploadSize's value (25 MB
// in demo mode), while a set one is kept in demo mode too, as PHP's config
// (architecture 7, 15). It returns a copy and leaves cfg as it was.
func Resolve(cfg *config.Config) *config.Config {
	c := *cfg
	if c.Uploads.MaxFileSize == 0 {
		c.Uploads.MaxFileSize = demo.New(c.Demo).MaxUploadSize(defaultMaxUploadSize)
	}
	return &c
}

// New opens the database in the data folder and builds the app. Its
// Config is Resolve(cfg).
func New(ctx context.Context, cfg *config.Config, o Options) (*App, error) {
	cfg = Resolve(cfg)
	a := &App{Config: cfg, Clock: o.Clock, Rand: o.Rand}
	if a.Clock == nil {
		a.Clock = SystemClock{}
	}
	if a.Rand == nil {
		a.Rand = SystemRandom
	}
	if o.LogOut == nil {
		o.LogOut = io.Discard
	}
	a.Logger = NewLogger(o.LogOut, cfg.LogLevel)

	box, err := NewBox(cfg, a.Rand)
	if err != nil {
		return nil, err
	}
	a.Box = box
	a.Demo = demo.New(cfg.Demo)

	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("opening the data folder: %w", err)
	}
	a.Data = root
	if o.Lock {
		// First, before anything in the folder changes.
		if a.lock, err = config.LockDataDir(root, cfg.DataDir); err != nil {
			_ = a.close(ctx, false)
			return nil, err
		}
	}
	if err := root.MkdirAll("tmp", 0o700); err != nil {
		_ = a.close(ctx, false)
		return nil, fmt.Errorf("creating the data folder's tmp/: %w", err)
	}

	drv := sqlite.Default
	if o.Driver != nil {
		drv = *o.Driver
	}
	db, err := store.Open(ctx, cfg.DatabasePath(), drv, store.Options{Migrate: o.Migrate, Now: a.Clock.Now})
	if err != nil {
		_ = a.close(ctx, false)
		return nil, fmt.Errorf("opening %s: %w", cfg.DatabasePath(), err)
	}
	a.Store = db
	a.Sessions = session.NewStore(db, session.Options{
		Lifetime: cfg.SessionLifetime, Secure: CookieSecure(cfg.SecureCookie), Now: a.Clock.Now, Rand: a.Rand,
	})
	return a, nil
}

// CookieSecure maps KLOG_SESSION_SECURE_COOKIE to the session cookie's
// Secure rule: unset follows the request's scheme, as Laravel's null does.
func CookieSecure(t config.Tri) session.CookieSecure {
	switch t {
	case config.True:
		return session.SecureAlways
	case config.False:
		return session.SecureNever
	}
	return session.SecureAuto
}

// SweepSpool removes request spool files a previous server left behind
// (a crash, or a request cut at shutdown). Only serve calls it, holding
// the data folder's lock (Options.Lock) and before it accepts connections:
// no other process spools in phase 3, and no other server is running.
func (a *App) SweepSpool() error {
	if err := a.Data.RemoveAll(spoolDir); err != nil {
		return fmt.Errorf("clearing %s: %w", spoolDir, err)
	}
	return nil
}

// NewBox builds the column box from KLOG_SECRET and KLOG_PREVIOUS_SECRETS.
func NewBox(cfg *config.Config, r io.Reader) (*secret.Box, error) {
	current, err := secret.ParseKey(cfg.Secret)
	if err != nil {
		return nil, fmt.Errorf("KLOG_SECRET: %w", err)
	}
	var previous []secret.Key
	for _, v := range cfg.PreviousSecrets {
		k, err := secret.ParseKey(v)
		if err != nil {
			return nil, fmt.Errorf("KLOG_PREVIOUS_SECRETS: %w", err)
		}
		previous = append(previous, k)
	}
	return secret.NewBox(r, current, previous...)
}

// Close checkpoints the WAL (so a stopped data folder is one file, 4.6),
// closes the database and the data folder, and releases the lock last
// (architecture 8.3 step 6).
func (a *App) Close(ctx context.Context) error {
	return a.close(ctx, true)
}

// CloseRunning closes without the checkpoint, for a shutdown that left
// requests running (architecture 8.3 step 5): the -wal file stays and
// SQLite recovers it at the next open.
func (a *App) CloseRunning() error {
	return a.close(context.Background(), false)
}

func (a *App) close(ctx context.Context, checkpoint bool) error {
	var errs []error
	if a.Store != nil {
		if checkpoint {
			errs = append(errs, a.Store.Checkpoint(ctx))
		}
		errs = append(errs, a.Store.Close())
	}
	if a.Data != nil {
		errs = append(errs, a.Data.Close())
	}
	if a.lock != nil {
		errs = append(errs, a.lock.Close())
		a.lock = nil
	}
	return errors.Join(errs...)
}
