// Package auth is Klog's authentication: passwords, the remember cookie,
// the session epoch, users, roles and deactivation, and (in later files)
// login, two-factor and invites (architecture 5.3 to 5.6). It never reads
// the clock or the random source itself: both come from Options.
package auth

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// Options configure a Service. app builds them.
type Options struct {
	DB       *store.DB
	Sessions *session.Store
	Now      func() time.Time
	Rand     io.Reader
	Logger   *slog.Logger
	Hasher   Hasher // nil means Bcrypt{}
	Cost     int    // KLOG_BCRYPT_COST
	// BcryptSlots bounds concurrent bcrypt work (architecture 5.6); app
	// passes max(2, GOMAXPROCS/2). Every Hash and Compare takes a slot,
	// never inside a Write and never held across one. Below 1 means 2.
	BcryptSlots int
	// Sleep waits out the login timebox; nil means time.Sleep.
	Sleep func(time.Duration)
	// Box opens and seals users.two_factor_secret and
	// users.two_factor_recovery_codes (k1:, AAD users.<column>:<id>).
	Box *secret.Box
	// RememberKeys are the secret.LabelRemember subkeys of the current
	// secret and then each previous one: cookies are issued with the first
	// and accepted under any.
	RememberKeys [][]byte
	// EmailCodeKey is the secret.LabelEmailCode subkey of the current
	// secret (a code lives ten minutes, so no previous key is needed).
	EmailCodeKey   []byte
	RecoveryCount  int           // 0 means 8
	CodeTTL        time.Duration // 0 means 10 minutes
	ChallengeMax   int           // 0 means 5
	ChallengeDecay time.Duration // 0 means 10 minutes
	// Mail sends the 2FA code and invite mails, always after the Write
	// that stored what they carry.
	Mail mail.Sender
	// Site is what those mails print about the app (KLOG_APP_NAME,
	// KLOG_URL, KLOG_MAIL_FROM and KLOG_MAIL_FROM_NAME).
	Site mail.Site
	// DefaultRememberDays is KLOG_TWO_FACTOR_REMEMBER_DAYS, the remembered
	// device lifetime when app_settings.two_factor_remember_days is unset
	// or empty (TwoFactorConfigService::rememberDays).
	DefaultRememberDays int
}

// Service is the auth API the web handlers and the CLI call.
type Service struct {
	o Options
	// slots is the bcrypt semaphore: a send takes a slot.
	slots chan struct{}
}

// New builds a Service. Now and Rand are required.
func New(o Options) *Service {
	if o.Now == nil || o.Rand == nil {
		panic("auth: Options.Now and Options.Rand are required")
	}
	if o.Hasher == nil {
		o.Hasher = Bcrypt{}
	}
	if o.BcryptSlots < 1 {
		o.BcryptSlots = 2
	}
	if o.Sleep == nil {
		o.Sleep = time.Sleep
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.RecoveryCount == 0 {
		o.RecoveryCount = 8
	}
	if o.CodeTTL == 0 {
		o.CodeTTL = 10 * time.Minute
	}
	if o.ChallengeMax == 0 {
		o.ChallengeMax = 5
	}
	if o.ChallengeDecay == 0 {
		o.ChallengeDecay = 10 * time.Minute
	}
	return &Service{o: o, slots: make(chan struct{}, o.BcryptSlots)}
}

// hash and compare are the only callers of the Hasher: each holds a bcrypt
// slot for exactly the one call, so no path can skip the semaphore. Neither
// may run inside a Write (store 4.1). A request that ends (its client went
// away) while waiting for a slot gives up: hash returns ctx's error, and
// compare reports no match, so a cancelled request never gets a yes.
func (s *Service) hash(ctx context.Context, password []byte) (string, error) {
	if err := s.acquire(ctx); err != nil {
		return "", err
	}
	defer func() { <-s.slots }()
	return s.o.Hasher.Hash(password, s.o.Cost)
}

func (s *Service) compare(ctx context.Context, hash string, password []byte) bool {
	if s.acquire(ctx) != nil {
		return false
	}
	defer func() { <-s.slots }()
	return s.o.Hasher.Compare(hash, password)
}

// acquire takes a bcrypt slot, or returns ctx's error once it ends. A slot
// won in the same instant ctx ended is given back.
func (s *Service) acquire(ctx context.Context) error {
	select {
	case s.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-s.slots
		return err
	}
	return nil
}

// reserve is store.Attempt for the login throttle and the challenge
// limiter. A key that is already blocked is refused from the read pool, so
// a client hammering it never takes the single writer to be told no; an
// open key is reserved in a short Write, where Attempt checks again, so
// parallel attempts still stay within max (D18).
func (s *Service) reserve(ctx context.Context, key string, max int, decay time.Duration) (store.Decision, error) {
	now := s.o.Now()
	blocked, retry, err := store.TooManyAttempts(ctx, s.o.DB.Read(), key, max, now)
	if err != nil {
		return store.Decision{}, err
	}
	if blocked {
		return store.Decision{RetryAfter: retry}, nil
	}
	var d store.Decision
	err = s.o.DB.Write(ctx, func(tx *store.Tx) (err error) {
		d, err = store.Attempt(tx.Context(), tx, key, max, decay, now)
		return err
	})
	return d, err
}
