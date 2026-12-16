// Package auth is Klog's authentication: passwords, the remember cookie,
// the session epoch, users, roles and deactivation, and (in later files)
// login, two-factor and invites (architecture 5.3 to 5.6). It never reads
// the clock or the random source itself: both come from Options.
package auth

import (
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
	o      Options
	hasher Hasher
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
	return &Service{o: o, hasher: o.Hasher, slots: make(chan struct{}, o.BcryptSlots)}
}

// hash and compare are the only callers of the Hasher: each holds a bcrypt
// slot for exactly the one call, so no path can skip the semaphore. Neither
// may run inside a Write (store 4.1).
func (s *Service) hash(password []byte) (string, error) {
	s.slots <- struct{}{}
	defer func() { <-s.slots }()
	return s.hasher.Hash(password, s.o.Cost)
}

func (s *Service) compare(hash string, password []byte) bool {
	s.slots <- struct{}{}
	defer func() { <-s.slots }()
	return s.hasher.Compare(hash, password)
}
