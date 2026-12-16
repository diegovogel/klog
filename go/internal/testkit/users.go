package testkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// UserOption changes the user CreateUser writes.
type UserOption func(*userSpec)

type userSpec struct {
	name          string
	password      string
	passwordSet   bool
	hash          string
	rememberToken store.Text
	tokenSet      bool
	deactivated   bool
	method        store.TwoFactorMethod
	totpSecret    string
	recoveryCodes []string
	codesSet      bool
	devices       []device
}

type device struct {
	token   string
	expires time.Time
}

// Password sets the user's password (default "password", as UserFactory).
func Password(pw string) UserOption {
	return func(u *userSpec) { u.password, u.passwordSet = pw, true }
}

// PasswordHash stores hash as the password column exactly, instead of a
// bcrypt of the password at the app's cost (an outdated cost or a $2a$
// prefix for the rehash cases).
func PasswordHash(hash string) UserOption { return func(u *userSpec) { u.hash = hash } }

// Name sets the user's name (default "Test User").
func Name(n string) UserOption { return func(u *userSpec) { u.name = n } }

// Deactivated sets deactivated_at to now (UserFactory::deactivated).
func Deactivated() UserOption { return func(u *userSpec) { u.deactivated = true } }

// RememberToken stores tok as remember_token, "" included (by default the
// factory's Str::random(10)).
func RememberToken(tok string) UserOption {
	return func(u *userSpec) { u.rememberToken, u.tokenSet = store.NewText(tok), true }
}

// NoRememberToken leaves remember_token NULL.
func NoRememberToken() UserOption {
	return func(u *userSpec) { u.rememberToken, u.tokenSet = store.Text{}, true }
}

// TwoFactor turns two-factor on and confirmed with method, as
// UserFactory::withTwoFactor: eight random recovery codes unless
// RecoveryCodes gives them.
func TwoFactor(method store.TwoFactorMethod) UserOption {
	return func(u *userSpec) { u.method = method }
}

// TOTPSecret stores s as two_factor_secret, sealed with the app's box.
func TOTPSecret(s string) UserOption { return func(u *userSpec) { u.totpSecret = s } }

// RecoveryCodes stores the codes as TwoFactorService::hashRecoveryCodes
// does (each bcrypt-hashed as given, at the app's cost), sealed with the
// app's box. With no codes the column holds an empty list.
func RecoveryCodes(codes ...string) UserOption {
	return func(u *userSpec) { u.recoveryCodes, u.codesSet = codes, true }
}

// RememberedDevice adds a two_factor_remembered_devices row for the cookie
// value token, expiring at expires.
func RememberedDevice(token string, expires time.Time) UserOption {
	return func(u *userSpec) { u.devices = append(u.devices, device{token, expires}) }
}

// defaultHashes caches the hash of "password" per cost, as UserFactory
// keeps static::$password.
var defaultHashes sync.Map // int -> string

// fixtureHash hashes pw with the real bcrypt at cost, never through the
// app's Hasher, so a recorder sees only the code under test.
func fixtureHash(t testing.TB, pw string, cost int) string {
	t.Helper()
	if pw == "password" {
		if h, ok := defaultHashes.Load(cost); ok {
			return h.(string)
		}
	}
	h, err := auth.Bcrypt{}.Hash([]byte(pw), cost)
	if err != nil {
		t.Fatalf("testkit: hashing a fixture password: %v", err)
	}
	if pw == "password" {
		defaultHashes.Store(cost, h)
	}
	return h
}

const insertUserSQL = `INSERT INTO users (name, email, email_verified_at, password, remember_token, role, deactivated_at,
two_factor_method, two_factor_confirmed_at, created_at, updated_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?3, ?3)`

const setTwoFactorColumnsSQL = `UPDATE users SET two_factor_secret = COALESCE(?1, two_factor_secret),
two_factor_recovery_codes = COALESCE(?2, two_factor_recovery_codes) WHERE id = ?3`

// CreateUser inserts a user as UserFactory does (verified now, a real hash
// of "password" at the app's bcrypt cost, a random 10-character
// remember_token) with the given role and options, and returns the row as
// stored. The password, tokens and codes it writes are added to the log
// scan, except the default "password".
func (a *App) CreateUser(t testing.TB, email string, role store.UserRole, opts ...UserOption) store.User {
	t.Helper()
	spec := userSpec{name: "Test User", password: "password"}
	for _, opt := range opts {
		opt(&spec)
	}
	if !spec.tokenSet {
		tok, err := secret.Alphanumeric(a.Rand, 10)
		if err != nil {
			t.Fatalf("testkit: CreateUser: %v", err)
		}
		spec.rememberToken = store.NewText(tok)
	}
	if spec.method != "" && !spec.codesSet {
		for range 8 {
			c, err := secret.Alphanumeric(a.Rand, 10)
			if err != nil {
				t.Fatalf("testkit: CreateUser: %v", err)
			}
			spec.recoveryCodes = append(spec.recoveryCodes, strings.ToUpper(c[:5]+"-"+c[5:]))
		}
		spec.codesSet = true
	}
	if spec.passwordSet {
		a.Sensitive(spec.password)
	}
	a.Sensitive(spec.rememberToken.V, spec.totpSecret)
	a.Sensitive(spec.recoveryCodes...)

	hash := spec.hash
	if hash == "" {
		hash = fixtureHash(t, spec.password, a.cost)
	}
	var codes []byte
	if spec.codesSet {
		hashes := make([]string, len(spec.recoveryCodes))
		for i, c := range spec.recoveryCodes {
			hashes[i] = fixtureHash(t, c, a.cost)
		}
		var err error
		if codes, err = json.Marshal(hashes); err != nil {
			t.Fatalf("testkit: CreateUser: %v", err)
		}
	}

	ctx := context.Background()
	now := a.clock.Now()
	stamp := store.FormatTime(now)
	var deactivated, method, confirmed store.Text
	if spec.deactivated {
		deactivated = store.NewText(stamp)
	}
	if spec.method != "" {
		method, confirmed = store.NewText(string(spec.method)), store.NewText(stamp)
	}
	var id int64
	err := a.Store.Write(ctx, func(tx *store.Tx) error {
		res, err := tx.ExecContext(tx.Context(), insertUserSQL,
			spec.name, email, stamp, hash, spec.rememberToken, string(role), deactivated, method, confirmed)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		var sealedSecret, sealedCodes store.Text
		if spec.totpSecret != "" {
			s, err := a.Box.Seal([]byte(spec.totpSecret), "users.two_factor_secret:"+strconv.FormatInt(id, 10))
			if err != nil {
				return err
			}
			sealedSecret = store.NewText(s)
		}
		if codes != nil {
			s, err := a.Box.Seal(codes, "users.two_factor_recovery_codes:"+strconv.FormatInt(id, 10))
			if err != nil {
				return err
			}
			sealedCodes = store.NewText(s)
		}
		if sealedSecret.Valid || sealedCodes.Valid {
			if _, err := tx.ExecContext(tx.Context(), setTwoFactorColumnsSQL, sealedSecret, sealedCodes, id); err != nil {
				return err
			}
		}
		for _, d := range spec.devices {
			a.Sensitive(d.token)
			if err := store.InsertDevice(tx.Context(), tx, id, DeviceHash(d.token), d.expires, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("testkit: CreateUser: %v", err)
	}
	return a.User(t, id)
}

// DeviceHash is how a two_factor_remember cookie value is stored:
// hash('sha256', $token), lowercase hex.
func DeviceHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// InviteOption changes the invite CreateInvite writes.
type InviteOption func(*inviteSpec)

type inviteSpec struct {
	token    string
	expires  time.Duration
	accepted bool
}

// InviteToken sets the invite's token (default a random 64 characters).
func InviteToken(tok string) InviteOption { return func(i *inviteSpec) { i.token = tok } }

// InviteExpired dates expires_at a day ago (UserInviteFactory::expired).
func InviteExpired() InviteOption { return func(i *inviteSpec) { i.expires = -24 * time.Hour } }

// InviteAccepted sets accepted_at to now (UserInviteFactory::accepted).
func InviteAccepted() InviteOption { return func(i *inviteSpec) { i.accepted = true } }

// CreateInvite inserts an invite for userID as
// UserInvite::factory()->for($user) does: a random 64-character token,
// expiring two days from now, unaccepted. The token is added to the log
// scan.
func (a *App) CreateInvite(t testing.TB, userID int64, opts ...InviteOption) store.UserInvite {
	t.Helper()
	spec := inviteSpec{expires: 2 * 24 * time.Hour}
	for _, opt := range opts {
		opt(&spec)
	}
	if spec.token == "" {
		tok, err := secret.Alphanumeric(a.Rand, 64)
		if err != nil {
			t.Fatalf("testkit: CreateInvite: %v", err)
		}
		spec.token = tok
	}
	a.Sensitive(spec.token)
	now := a.clock.Now()
	var inv store.UserInvite
	err := a.Store.Write(context.Background(), func(tx *store.Tx) (err error) {
		if inv, err = store.InsertInvite(tx.Context(), tx, userID, spec.token, now.Add(spec.expires), now); err != nil {
			return err
		}
		if spec.accepted {
			if _, err = store.ClaimInvite(tx.Context(), tx, inv.ID, now); err != nil {
				return err
			}
			inv.AcceptedAt = store.NewText(store.FormatTime(now))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("testkit: CreateInvite: %v", err)
	}
	return inv
}
