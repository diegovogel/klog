// Package testkit builds a whole app for a test (architecture 13.2): a
// temporary data folder, a migrated database, a fixed clock and a seeded
// random source, so a test never depends on the wall clock or on luck.
// Phase 3 has no HTTP layer yet; Client, Mail, Seed, DrainJobs and Tick
// come with the phases that build what they drive.
package testkit

import (
	"bytes"
	"context"
	"encoding/base64"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/config"
)

// Start is the time every test begins at.
var Start = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

// Secret is KLOG_SECRET in tests: a fixed test value, never a real key.
var Secret = base64.StdEncoding.EncodeToString([]byte("testkit-secret-not-real-32-bytes"))

// Clock is a settable clock, safe for concurrent use.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// Now is the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Set moves the clock to t.
func (c *Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

// Advance moves the clock forward by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// App is an app under test.
type App struct {
	*app.App
	clock *Clock
	log   *syncBuffer
}

// Option changes how New builds the app.
type Option func(*options)

type options struct {
	env    []string
	config []func(*config.Config)
	seed   [32]byte
}

// WithDemo turns demo mode on.
func WithDemo() Option { return WithEnv("KLOG_DEMO=true") }

// WithEnv adds KLOG_* settings, as the environment would.
func WithEnv(kv ...string) Option { return func(o *options) { o.env = append(o.env, kv...) } }

// WithConfig changes the loaded configuration before the app is built.
func WithConfig(fn func(*config.Config)) Option {
	return func(o *options) { o.config = append(o.config, fn) }
}

// WithSeed changes the random source's seed.
func WithSeed(seed [32]byte) Option { return func(o *options) { o.seed = seed } }

// New builds an app in a temporary data folder and closes it when the test
// ends.
func New(t testing.TB, opts ...Option) *App {
	t.Helper()
	o := &options{}
	for _, opt := range opts {
		opt(o)
	}
	env := append([]string{
		"KLOG_URL=http://localhost",
		"KLOG_DATA_DIR=" + t.TempDir(),
		"KLOG_SECRET=" + Secret,
		"KLOG_MAIL_TRANSPORT=log",
		"KLOG_LOG_LEVEL=debug",
	}, o.env...)
	cfg, err := config.Load(env, "")
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	for _, fn := range o.config {
		fn(cfg)
	}
	clock := &Clock{now: Start}
	log := &syncBuffer{}
	a, err := app.New(context.Background(), cfg, app.Options{
		Clock: clock, Rand: &lockedReader{r: rand.NewChaCha8(o.seed)}, LogOut: log, Migrate: true,
	})
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	t.Cleanup(func() {
		if err := a.Close(context.Background()); err != nil {
			t.Errorf("testkit: closing the app: %v", err)
		}
	})
	return &App{App: a, clock: clock, log: log}
}

// Clock is the app's clock.
func (a *App) Clock() *Clock { return a.clock }

// Logs is everything the app logged so far, as JSON lines.
func (a *App) Logs() string { return a.log.String() }

// lockedReader makes the seeded source safe for concurrent use, as
// crypto/rand.Reader is in production: ChaCha8 is not.
type lockedReader struct {
	mu sync.Mutex
	r  *rand.ChaCha8
}

func (l *lockedReader) Read(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.r.Read(p)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
