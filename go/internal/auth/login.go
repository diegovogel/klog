package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// The login throttle (LoginRequest::ensureIsNotRateLimited): five attempts
// per key, in the window RateLimiter::hit opens by default.
const (
	loginMaxAttempts = 5
	loginDecay       = 60 * time.Second
)

// timebox is SessionGuard::attemptWhen's Timebox: a failed attempt takes at
// least this long, a successful one returns at once.
const timebox = 200 * time.Millisecond

// ErrFailed is auth.failed, every refused login's message.
var ErrFailed = errors.New("These credentials do not match our records.")

// ErrDemoUnavailable is DemoLoginController's abort_if(..., 503) message.
var ErrDemoUnavailable = errors.New("Demo account is not available.")

// ThrottledError is auth.throttle: the login key used its five attempts.
// Seconds is RateLimiter::availableIn.
type ThrottledError struct{ Seconds int }

func (e *ThrottledError) Error() string {
	return fmt.Sprintf("Too many login attempts. Please try again in %d seconds.", e.Seconds)
}

// LoginInput is LoginRequest's validated input and the client IP.
type LoginInput struct {
	Email, Password, IP string
	Remember            bool
}

// LoginResult is a successful login: the users row the password was checked
// against, and the klog_remember value to set ("" without remember).
type LoginResult struct {
	User     store.User
	Remember string
}

// Login is LoginRequest::authenticate with SessionGuard::attemptWhen
// (architecture 5.3, design 2.2):
//
//  1. The throttle attempt is reserved in its own short Write before any
//     bcrypt (D18), so a flood of one key costs at most five comparisons a
//     window; a key already blocked is refused without the Write (reserve).
//     PHP checks, verifies, then counts a failure; a success clears the key
//     either way, so the counts agree sequentially.
//  2. Inside the 200 ms timebox: the user by exact email; an unknown email
//     spends one hash as a known one does (TimingSafeUserProvider); a known
//     one gets one comparison, and only then the active check, so a
//     deactivated account costs the same.
//  3. A failure waits out the timebox and is ErrFailed. A success returns at
//     once: any rehash is computed before the Write, then one Write clears
//     the key, rehashes (guarded by the hash just verified), sets the
//     remember token when remembering and it is empty, and LAST signs sess
//     in at the epoch of the row the password was checked against (D40), so
//     a revocation racing the login kills the session at its next request.
func (s *Service) Login(ctx context.Context, sess *session.Session, in LoginInput) (LoginResult, error) {
	key := ThrottleKey(in.Email, in.IP)
	d, err := s.reserve(ctx, key, loginMaxAttempts, loginDecay)
	if err != nil {
		return LoginResult{}, err
	}
	if !d.Allowed {
		return LoginResult{}, &ThrottledError{Seconds: int(d.RetryAfter / time.Second)}
	}

	start := s.o.Now()
	res, err := s.attempt(ctx, sess, key, in)
	if err == nil {
		return res, nil
	}
	// Timebox::call waits out the remainder after a failure, an exception
	// included.
	if rest := timebox - s.o.Now().Sub(start); rest > 0 {
		s.o.Sleep(rest)
	}
	return LoginResult{}, err
}

// attempt is the timeboxed part of Login; a refused login is refusal(ctx).
func (s *Service) attempt(ctx context.Context, sess *session.Session, key string, in LoginInput) (LoginResult, error) {
	u, found, err := store.UserByEmail(ctx, s.o.DB.Read(), in.Email)
	if err != nil {
		return LoginResult{}, err
	}
	if !found {
		s.spendOneHash(ctx, in.Password)
		return LoginResult{}, refusal(ctx)
	}
	if !s.CheckPassword(ctx, u, in.Password) || u.DeactivatedAt.Valid {
		return LoginResult{}, refusal(ctx)
	}

	// rehashPasswordIfRequired: Hash::make of the submitted password, which
	// a NUL byte makes "Bcrypt hashing not supported." (a 500).
	var newHash string
	if s.NeedsRehash(u.Password) {
		if newHash, err = s.HashPassword(ctx, in.Password); err != nil {
			return LoginResult{}, err
		}
	}
	// ensureRememberTokenIsSet writes a token only when the row read holds
	// none; the cookie is made over the token of the row the password was
	// checked against, as queueRecallerCookie reads the model.
	var token string
	if in.Remember && tokenEmpty(u.RememberToken) {
		if token, err = secret.Alphanumeric(s.o.Rand, rememberTokenLength); err != nil {
			return LoginResult{}, fmt.Errorf("auth: new remember token: %w", err)
		}
	}

	stored := u
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		c := tx.Context()
		if err := store.ClearAttempts(c, tx, key); err != nil {
			return err
		}
		if newHash != "" {
			rehashed, err := store.RehashPassword(c, tx, u.ID, u.Password, newHash, s.o.Now())
			if err != nil {
				return err
			}
			if rehashed {
				stored.Password = newHash
			}
		}
		if token != "" {
			// A token written meanwhile (a revocation cycling it) is left,
			// and this login then sets no remember cookie (D57).
			set, err := store.SetRememberTokenIfEmpty(c, tx, u.ID, token)
			if err != nil {
				return err
			}
			if set {
				stored.RememberToken = store.NewText(token)
			}
		}
		// Last: Login changes sess in memory, which a later failing
		// statement could not roll back.
		return s.o.Sessions.Login(tx, sess, u.ID, u.SessionEpoch)
	})
	if err != nil {
		return LoginResult{}, err
	}
	res := LoginResult{User: u}
	if in.Remember && !tokenEmpty(stored.RememberToken) {
		// queueRecallerCookie runs after the rehash and the token. An
		// empty token here lost the fill to a revocation (D57).
		res.Remember = s.RememberValue(stored)
	}
	return res, nil
}

// refusal is a refused login's error: ErrFailed, or ctx's error when the
// request ended while it waited for bcrypt (no answer is owed then).
func refusal(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrFailed
}

// LoginByRemember is SessionGuard::user's recaller fallback
// (userFromRecaller, architecture 5.3): a well-formed cookie whose user
// exists, holds a non-empty remember_token and matches the MAC under one of
// the keys signs sess in at the epoch of the row just read, as the Login
// event's StampAuthEpoch does. ok false (with a nil error) is a cookie that
// failed a check: nobody is signed in and the caller leaves the cookie
// alone. deactivated_at is not looked at (retrieveByToken does not): the
// user-active step kicks such a user. cycled is the cookie re-issued under
// the current key when it matched under a previous one, else "".
func (s *Service) LoginByRemember(ctx context.Context, sess *session.Session, cookie string) (u store.User, cycled string, ok bool, err error) {
	id, mac, parsed := s.ParseRemember(cookie)
	if !parsed {
		return store.User{}, "", false, nil
	}
	u, found, err := store.UserByID(ctx, s.o.DB.Read(), id)
	if err != nil || !found {
		return store.User{}, "", false, err
	}
	match, previous := s.RememberMatches(u, mac)
	if !match {
		return store.User{}, "", false, nil
	}
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return s.o.Sessions.Login(tx, sess, u.ID, u.SessionEpoch)
	})
	if err != nil {
		return store.User{}, "", false, err
	}
	if previous {
		cycled = s.RememberValue(u)
	}
	return u, cycled, true, nil
}

// Logout is SessionGuard::logout and the session's invalidate: the user's
// remember_token is cycled unless it is empty (every remember cookie of the
// user dies; updated_at stays), then the session starts over with a new ID
// and CSRF token. u is the signed-in user as the request loaded it (nil:
// nothing to cycle). The response forgets the cookies (the handler).
func (s *Service) Logout(ctx context.Context, sess *session.Session, u *store.User) error {
	if u != nil && !tokenEmpty(u.RememberToken) {
		token, err := secret.Alphanumeric(s.o.Rand, rememberTokenLength)
		if err != nil {
			return fmt.Errorf("auth: new remember token: %w", err)
		}
		err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
			return store.CycleRememberToken(tx.Context(), tx, u.ID, token)
		})
		if err != nil {
			return err
		}
	}
	return s.o.Sessions.Invalidate(ctx, sess)
}

// DemoLogin is DemoLoginController::store after its demo-mode check: the
// active user with the demo email is signed in at its row's epoch (no
// remember cookie). None is ErrDemoUnavailable.
func (s *Service) DemoLogin(ctx context.Context, sess *session.Session, email string) (store.User, error) {
	u, found, err := store.UserByEmail(ctx, s.o.DB.Read(), email)
	if err != nil {
		return store.User{}, err
	}
	if !found || u.DeactivatedAt.Valid {
		return store.User{}, ErrDemoUnavailable
	}
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return s.o.Sessions.Login(tx, sess, u.ID, u.SessionEpoch)
	})
	if err != nil {
		return store.User{}, err
	}
	return u, nil
}
