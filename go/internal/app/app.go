// Package app is the composition root: it builds the clock, the random
// source, the logger and the store from the configuration and hands them to
// the services (architecture 1). It is the only package that reads the wall
// clock or crypto/rand; everything else takes them from here, so tests
// substitute fixed ones. It builds the data layer, the data folder's root
// and its media/ sub-root, the process's tmp/<pid>/ work folder, the file
// removals, the session store, the mail sender and the auth service; cli
// serve hands them to web, and Serve runs the job worker and the scheduler
// beside it.
package app

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/proc"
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
	// Tmp gives the app its own work folder, data/tmp/<pid>/, locked
	// through its owner.lock for the app's life (architecture 9.2): every
	// process that writes under tmp/ (the server's request spool, later
	// conversions) sets it. Close removes the folder.
	Tmp bool
	// BcryptCost replaces KLOG_BCRYPT_COST when not 0 (testkit's cost 4,
	// below what configuration accepts, architecture 5.6).
	BcryptCost int
	// Hasher replaces auth.Bcrypt (testkit's recorders). Nil: auth.Bcrypt.
	Hasher auth.Hasher
	// Mail replaces the sender KLOG_MAIL_TRANSPORT names (testkit's
	// recorder). Nil: SMTP or the log transport.
	Mail mail.Sender
	// Sleep waits out the login timebox. Nil: time.Sleep.
	Sleep func(time.Duration)
	// Resolver and Dial replace what outbound requests reach the network
	// with (testkit's fake internet). Nil: the system resolver, and a
	// dialer that refuses non-public addresses.
	Resolver netguard.Resolver
	Dial     netguard.DialFunc
	// Browser takes the screenshots of web clippings (testkit's fake).
	// Nil: the Chromium KLOG_CHROMIUM_PATH names or one that is found.
	Browser clippings.Browser
	// MailDrain is how long Close waits for queued error mail; 0 is
	// DefaultMailDrain.
	MailDrain time.Duration
	// SearchPath is the PATH the browser is looked up in, the server
	// process's. "" is proc.DefaultPath.
	SearchPath string
}

// App holds the shared parts.
type App struct {
	Config *config.Config
	Clock  Clock
	Rand   io.Reader
	// Logger redacts by key and mails what is logged at error.
	Logger *slog.Logger
	Store  *store.DB
	// Box seals and opens the 2FA columns (architecture 4.2).
	Box *secret.Box
	// Data is the data folder, opened once (architecture 9.2): the
	// maintenance marker, media/, chunks/ and the work folders under tmp/.
	Data     *os.Root
	Sessions *session.Store
	Demo     demo.Policy
	// Gate holds writes off during a demo reset; nil outside demo mode.
	Gate *demo.Gate
	// Mail sends the app's mail: SMTP or the log transport, per
	// KLOG_MAIL_TRANSPORT.
	Mail mail.Sender
	// Auth is the auth service over Store and Sessions.
	Auth *auth.Service
	// Media is Data's media/ folder as its own root, for confined reads
	// (media serving, architecture 9.2).
	Media *os.Root
	// Tmp is the app's work folder in Data, "tmp/<pid>" (Options.Tmp), or
	// "" without one.
	Tmp string
	// Removals removes files under media/ and chunks/ beside a media
	// backup (architecture 4.6). Whoever runs the app drains it: serve
	// runs it in the background, a CLI command drains it before it ends.
	Removals *media.Removals
	// Uploads stores chunks, assembles them and cancels upload sessions
	// (architecture 9.3); its per-session locks are the process's.
	Uploads *media.Uploads
	// Net sends requests to addresses users supply.
	Net *netguard.Client
	// Browser takes screenshots, one at a time across the data folder's
	// processes (data/heavy.lock).
	Browser clippings.Browser
	// JobHandlers are the worker's handlers by job kind (architecture
	// 8.1). A job of a kind with none fails at once.
	JobHandlers map[string]jobs.Handler
	// wake nudges the worker (WakeJobs); one nudge is kept.
	wake chan struct{}
	// worker is the one Serve runs, for a reset to pause; nil until then.
	worker *jobs.Worker
	// resetMu keeps one demo reset at a time, demo:reset's cache lock.
	resetMu sync.Mutex
	// lock is data/klog.lock while held (Options.Lock).
	lock *os.File
	// tmpLock is Tmp's owner.lock while held (Options.Tmp).
	tmpLock *os.File
	// errMail is Logger's handler; mailDrain is Options.MailDrain.
	errMail   *mail.ErrorHandler
	mailDrain time.Duration
}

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
func New(ctx context.Context, cfg *config.Config, o Options) (_ *App, err error) {
	cfg = Resolve(cfg)
	a := &App{Config: cfg, Clock: o.Clock, Rand: o.Rand, JobHandlers: map[string]jobs.Handler{}, wake: make(chan struct{}, 1)}
	if a.Clock == nil {
		a.Clock = SystemClock{}
	}
	if a.Rand == nil {
		a.Rand = SystemRandom
	}
	if o.LogOut == nil {
		o.LogOut = io.Discard
	}
	if a.mailDrain = o.MailDrain; a.mailDrain <= 0 {
		a.mailDrain = DefaultMailDrain
	}
	inner := NewLogger(o.LogOut, cfg.LogLevel)
	a.Mail = o.Mail
	if a.Mail == nil {
		a.Mail = NewMailSender(cfg, inner, a.Clock.Now, a.Rand)
	}
	a.startErrorMail(inner, a.Mail)

	box, err := NewBox(cfg, a.Rand)
	if err != nil {
		return nil, err
	}
	a.Box = box
	a.Demo = demo.New(cfg.Demo)
	if a.Demo.On() {
		a.Gate = demo.NewGate()
	}
	a.Net = netguard.NewClient(netguard.Config{Resolver: o.Resolver, Dial: o.Dial})

	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("opening the data folder: %w", err)
	}
	a.Data = root
	a.errMail.UseData(root)
	// From here a failure lets go of what was opened and taken.
	defer func() {
		if err != nil {
			_ = a.close(ctx, false, true)
		}
	}()
	if o.Lock {
		// First, before anything in the folder changes.
		if a.lock, err = config.LockDataDir(root, cfg.DataDir); err != nil {
			return nil, err
		}
	}
	if err := root.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, fmt.Errorf("creating the data folder's tmp/: %w", err)
	}
	if o.Tmp {
		left := a.leftovers()
		if a.Tmp, a.tmpLock, err = takeTmp(root, os.Getpid(), a.Rand, left); err != nil {
			return nil, fmt.Errorf("taking the data folder's work folder: %w", err)
		}
		for _, err := range left.errs {
			a.Logger.Warn("A program left in the work folder could not be stopped", "error", err.Error())
		}
	}
	// A fresh data folder has no media/, and OpenRoot needs it.
	if err := root.MkdirAll("media", 0o700); err != nil {
		return nil, fmt.Errorf("creating the data folder's media/: %w", err)
	}
	if a.Media, err = root.OpenRoot("media"); err != nil {
		return nil, fmt.Errorf("opening the data folder's media/: %w", err)
	}
	a.Removals = media.NewRemovals(root, a.Logger)
	a.Browser = o.Browser
	if a.Browser == nil {
		a.Browser = &clippings.Chrome{
			Configured: cfg.Media.ChromiumPath, SearchPath: o.SearchPath, NoSandbox: cfg.Media.ChromiumNoSandbox,
			Exec: &proc.Exec{Heavy: a.heavyGate}, Log: a.Logger,
		}
	}

	drv := sqlite.Default
	if o.Driver != nil {
		drv = *o.Driver
	}
	db, err := store.Open(ctx, cfg.DatabasePath(), drv, store.Options{Migrate: o.Migrate, Now: a.Clock.Now})
	if errors.Is(err, store.ErrNoDatabase) {
		return nil, err // a new install, not a fault: nothing to log or mail
	}
	if err != nil {
		err = fmt.Errorf("opening %s: %w", cfg.DatabasePath(), err)
		if ctx.Err() == nil {
			// A broken database is worth a mail; the close sends it.
			a.Logger.LogAttrs(ctx, slog.LevelError, err.Error(), slog.Any("err", err))
		}
		return nil, err
	}
	a.Store = db
	a.errMail.UseStore(db)
	a.Uploads = &media.Uploads{DB: db, Data: root, Now: a.Clock.Now, Rand: a.Rand, Logger: a.Logger, Removals: a.Removals}
	a.Sessions = session.NewStore(db, session.Options{
		Lifetime: cfg.SessionLifetime, Secure: CookieSecure(cfg.SecureCookie), Now: a.Clock.Now, Rand: a.Rand,
	})
	ao, err := a.authOptions(o)
	if err != nil {
		return nil, err
	}
	a.Auth = auth.New(ao)
	return a, nil
}

// NewMailSender is the sender KLOG_MAIL_TRANSPORT names: the log transport,
// or SMTP with the KLOG_SMTP_* settings, sending as KLOG_MAIL_FROM and
// naming itself after KLOG_URL's host in EHLO and Message-ID.
func NewMailSender(cfg *config.Config, logger *slog.Logger, now func() time.Time, r io.Reader) mail.Sender {
	if cfg.Mail.Transport == "log" {
		return mail.NewLog(logger, now)
	}
	return mail.NewSMTP(mail.SMTPOptions{
		Host:     cfg.Mail.SMTPHost,
		Port:     cfg.Mail.SMTPPort,
		TLS:      cfg.Mail.SMTPTLS,
		Username: cfg.Mail.SMTPUsername,
		Password: cfg.Mail.SMTPPassword,
		From:     mailFrom(cfg),
		Hostname: cfg.URL.Hostname(),
		Now:      now,
		Rand:     r,
	})
}

func mailFrom(cfg *config.Config) mail.Address {
	return mail.Address{Name: cfg.Mail.FromName, Email: cfg.Mail.From}
}

// BcryptSlots is the size of the bcrypt semaphore (architecture 5.6):
// half the processors Go may use, and never fewer than 2.
func BcryptSlots() int { return max(2, runtime.GOMAXPROCS(0)/2) }

// authOptions are the auth service's options: the app's store, sessions,
// clock, random source, box and mail sender, the remember-cookie subkeys of
// KLOG_SECRET and then of each KLOG_PREVIOUS_SECRETS value (cookies are
// issued under the first and accepted under any), the email-code subkey
// of KLOG_SECRET alone (a code lives ten minutes), and
// KLOG_TWO_FACTOR_REMEMBER_DAYS.
func (a *App) authOptions(o Options) (auth.Options, error) {
	current, previous, err := parseKeys(a.Config)
	if err != nil {
		return auth.Options{}, err
	}
	remember := [][]byte{current.Subkey(secret.LabelRemember)}
	for _, k := range previous {
		remember = append(remember, k.Subkey(secret.LabelRemember))
	}
	cost := a.Config.BcryptCost
	if o.BcryptCost != 0 {
		cost = o.BcryptCost
	}
	return auth.Options{
		DB:           a.Store,
		Sessions:     a.Sessions,
		Now:          a.Clock.Now,
		Rand:         a.Rand,
		Logger:       a.Logger,
		Hasher:       o.Hasher,
		Cost:         cost,
		BcryptSlots:  BcryptSlots(),
		Sleep:        o.Sleep,
		Box:          a.Box,
		RememberKeys: remember,
		EmailCodeKey: current.Subkey(secret.LabelEmailCode),
		Mail:         a.Mail,
		Site:         mail.Site{AppName: a.Config.AppName, URL: a.Config.URL, From: mailFrom(a.Config)},

		DefaultRememberDays: a.Config.TwoFactorRememberDays,
	}, nil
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

// SpoolDir is where the app's requests spool file parts, one folder per
// request: http/ in its work folder. It is "" without Options.Tmp.
func (a *App) SpoolDir() string {
	if a.Tmp == "" {
		return ""
	}
	return a.Tmp + "/http"
}

// NewBox builds the column box from KLOG_SECRET and KLOG_PREVIOUS_SECRETS.
func NewBox(cfg *config.Config, r io.Reader) (*secret.Box, error) {
	current, previous, err := parseKeys(cfg)
	if err != nil {
		return nil, err
	}
	return secret.NewBox(r, current, previous...)
}

// parseKeys reads KLOG_SECRET and each KLOG_PREVIOUS_SECRETS value.
func parseKeys(cfg *config.Config) (current secret.Key, previous []secret.Key, err error) {
	if current, err = secret.ParseKey(cfg.Secret); err != nil {
		return secret.Key{}, nil, fmt.Errorf("KLOG_SECRET: %w", err)
	}
	for _, v := range cfg.PreviousSecrets {
		k, err := secret.ParseKey(v)
		if err != nil {
			return secret.Key{}, nil, fmt.Errorf("KLOG_PREVIOUS_SECRETS: %w", err)
		}
		previous = append(previous, k)
	}
	return current, previous, nil
}

// Close checkpoints the WAL (so a stopped data folder is one file, 4.6),
// closes the database, removes the app's work folder while its lock is
// still held, closes the data folder, and releases the lock last
// (architecture 8.3 step 6). Removals still queued are not drained here:
// the caller drains them with its own deadline first.
func (a *App) Close(ctx context.Context) error {
	return a.close(ctx, true, true)
}

// CloseRunning closes without the checkpoint. A shutdown that left requests
// running uses it (architecture 8.3 step 5): the -wal file stays and SQLite
// recovers it at the next open. The work folder stays too, since a running
// request may still spool into it; its lock is released, so the next start's
// sweep removes it.
//
// A CLI command that runs beside a server uses it too. There a reader
// holding the WAL makes the TRUNCATE checkpoint wait out the busy timeout,
// holding up writes meanwhile, and fail a command whose work is already
// committed. Such a command has no work folder, and SQLite still checkpoints
// when the last connection closes, so on a stopped data folder it leaves one
// file.
func (a *App) CloseRunning() error {
	return a.close(context.Background(), false, false)
}

// close closes what New opened; removeTmp removes the work folder before
// its lock is released.
func (a *App) close(ctx context.Context, checkpoint, removeTmp bool) error {
	var errs []error
	a.stopErrorMail()
	if a.Store != nil {
		if checkpoint {
			errs = append(errs, a.Store.Checkpoint(ctx))
		}
		errs = append(errs, a.Store.Close())
	}
	if a.Media != nil {
		errs = append(errs, a.Media.Close())
		a.Media = nil
	}
	if a.tmpLock != nil {
		if removeTmp {
			if err := a.Data.RemoveAll(a.Tmp); err != nil {
				errs = append(errs, fmt.Errorf("removing %s: %w", a.Tmp, err))
			}
		}
		errs = append(errs, a.tmpLock.Close())
		a.tmpLock = nil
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
