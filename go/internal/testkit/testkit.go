// Package testkit builds a whole app for a test (architecture 13.2): a
// temporary data folder, a migrated database, a fixed clock and a seeded
// random source, so a test never depends on the wall clock or on luck.
// Mail goes to a MailRecorder, the login timebox to a SleepRecorder, and
// bcrypt runs at cost 4. At the end of each test the captured logs are
// scanned for the test's secrets. DrainJobs runs queued jobs and Tick the
// scheduled tasks; Seed comes with what it drives.
package testkit

import (
	"bytes"
	"context"
	"encoding/base64"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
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
	clock  *Clock
	log    *syncBuffer
	mail   *MailRecorder
	sleeps *SleepRecorder
	scan   sensitive
	// cost is the bcrypt cost of the app's auth service and of the
	// password hashes CreateUser writes.
	cost int
	// fixtures numbers the authors and media the memory fixtures make.
	fixtures atomic.Int64
}

// DefaultBcryptCost is the bcrypt cost tests run at (architecture 5.6:
// set through testkit, never through configuration, which refuses it).
const DefaultBcryptCost = 4

// Option changes how New builds the app.
type Option func(*options)

type options struct {
	env      []string
	config   []func(*config.Config)
	cost     int
	hasher   auth.Hasher
	realMail bool
	internet *Internet
	browser  clippings.Browser
	driver   *sqlite.Driver
}

// WithDemo turns demo mode on.
func WithDemo() Option { return WithEnv("KLOG_DEMO=true") }

// WithEnv adds KLOG_* settings, as the environment would.
func WithEnv(kv ...string) Option { return func(o *options) { o.env = append(o.env, kv...) } }

// WithConfig changes the loaded configuration before the app is built.
func WithConfig(fn func(*config.Config)) Option {
	return func(o *options) { o.config = append(o.config, fn) }
}

// WithBcryptCost sets the bcrypt cost of the auth service and of the
// fixture password hashes (12 is production's default and the cost the
// dummy hash was made at).
func WithBcryptCost(n int) Option { return func(o *options) { o.cost = n } }

// WithHasher replaces the auth service's bcrypt (a recorder that counts
// compares). CreateUser's fixture hashes never go through it.
func WithHasher(h auth.Hasher) Option { return func(o *options) { o.hasher = h } }

// WithRealMail sends through the transport KLOG_MAIL_TRANSPORT names (the
// log transport by default) instead of the MailRecorder.
func WithRealMail() Option { return func(o *options) { o.realMail = true } }

// WithBrowser gives the app b to take screenshots with; without it there is
// none installed.
func WithBrowser(b clippings.Browser) Option { return func(o *options) { o.browser = b } }

// WithDriver opens the database with d (storetest's Faults).
func WithDriver(d sqlite.Driver) Option { return func(o *options) { o.driver = &d } }

// New builds an app in a temporary data folder and closes it when the test
// ends. Without WithInternet it has no network: it knows no host name and
// connects nowhere.
func New(t testing.TB, opts ...Option) *App {
	t.Helper()
	o := &options{cost: DefaultBcryptCost, browser: &Browser{}}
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
	ta := &App{clock: clock, log: &syncBuffer{}, mail: &MailRecorder{}, sleeps: &SleepRecorder{}, cost: o.cost}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "KLOG_SECRET="); ok {
			ta.scan.add(v)
		} else if v, ok := strings.CutPrefix(kv, "KLOG_PREVIOUS_SECRETS="); ok {
			for p := range strings.SplitSeq(v, ",") {
				ta.scan.add(strings.TrimSpace(p))
			}
		}
	}
	ao := app.Options{
		Clock: clock, Rand: &lockedReader{r: rand.NewChaCha8([32]byte{})}, LogOut: ta.log, Migrate: true, Tmp: true,
		BcryptCost: o.cost, Hasher: o.hasher, Sleep: ta.sleeps.Sleep, Browser: o.browser, Driver: o.driver,
	}
	ao.Resolver, ao.Dial = o.internet.network()
	if !o.realMail {
		ao.Mail = ta.mail
	}
	a, err := app.New(context.Background(), cfg, ao)
	if err != nil {
		t.Fatalf("testkit: %v", err)
	}
	ta.App = a
	// Registered first, so it runs last: after the test's own cleanups
	// and the close.
	t.Cleanup(func() { ta.scanLogs(t) })
	forgetAtEnd(t)
	t.Cleanup(func() {
		if err := a.Close(context.Background()); err != nil {
			t.Errorf("testkit: closing the app: %v", err)
		}
	})
	// Registered after the close, so it runs before it, and after the
	// test's own cleanups (architecture 4.5).
	t.Cleanup(func() { ta.checkSearchIndex(t) })
	return ta
}

// Auth is the app's auth service.
func (a *App) Auth() *auth.Service { return a.App.Auth }

// Mail is the recorder the app sends mail through (unused with
// WithRealMail).
func (a *App) Mail() *MailRecorder { return a.mail }

// Sleeps records the login timebox's waits.
func (a *App) Sleeps() *SleepRecorder { return a.sleeps }

// BcryptCost is the cost the app hashes at.
func (a *App) BcryptCost() int { return a.cost }

// User reads the users row id as stored now.
func (a *App) User(t testing.TB, id int64) store.User {
	t.Helper()
	u, ok, err := store.UserByID(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("testkit: user %d: %v (found %v)", id, err, ok)
	}
	return u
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
