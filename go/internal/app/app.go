// Package app is the composition root: it builds the clock, the random
// source, the logger and the store from the configuration and hands them to
// the services (architecture 1). It is the only package that reads the wall
// clock or crypto/rand; everything else takes them from here, so tests
// substitute fixed ones. Phase 3 builds the data layer only: no HTTP routes,
// worker or scheduler yet.
package app

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/secret"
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
}

// New opens the database in the data folder and builds the app.
func New(ctx context.Context, cfg *config.Config, o Options) (*App, error) {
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

	drv := sqlite.Default
	if o.Driver != nil {
		drv = *o.Driver
	}
	db, err := store.Open(ctx, cfg.DatabasePath(), drv, store.Options{Migrate: o.Migrate, Now: a.Clock.Now})
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", cfg.DatabasePath(), err)
	}
	a.Store = db
	return a, nil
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

// Close checkpoints the WAL (so a stopped data folder is one file, 4.6) and
// closes the database.
func (a *App) Close(ctx context.Context) error {
	if a.Store == nil {
		return nil
	}
	cpErr := a.Store.Checkpoint(ctx)
	if err := a.Store.Close(); err != nil {
		return err
	}
	return cpErr
}
