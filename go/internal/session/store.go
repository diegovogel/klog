// Package session ports Laravel's session as Klog uses it on the database
// driver (Illuminate\Session\Store, DatabaseSessionHandler, StartSession):
// a row per session keyed by the SHA-256 of the cookie value, flash data
// that lives for one following request, old input, error bags, the
// intended and previous URL, and the 40-character CSRF token. Architecture
// 5.1 and 5.2.
package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// CookieSecure is KLOG_SESSION_SECURE_COOKIE: unset, true or false (the
// integrator maps config.Tri). session may not import config.
type CookieSecure uint8

const (
	// SecureAuto marks the cookie Secure exactly when the request is HTTPS,
	// as Symfony's Response::prepare does for a cookie whose secure is null
	// (setSecureDefault).
	SecureAuto CookieSecure = iota
	SecureAlways
	SecureNever
)

// CookieName is the session cookie (architecture 5.1).
const CookieName = "klog_session"

const (
	idBytes     = 32 // the cookie value: 32 random bytes, unpadded base64url
	tokenLength = 40 // Laravel's Str::random(40) CSRF token
)

// Options configure a Store.
type Options struct {
	Lifetime time.Duration // KLOG_SESSION_LIFETIME
	Secure   CookieSecure
	Now      func() time.Time
	Rand     io.Reader
}

// Store loads and saves sessions.
type Store struct {
	db *store.DB
	o  Options
}

// NewStore returns a Store over db.
func NewStore(db *store.DB, o Options) *Store { return &Store{db: db, o: o} }

// Load reads the session the request's cookie names. A missing or unknown
// cookie, or a session idle for longer than the lifetime, gives a fresh,
// unsaved Session with a new ID and token. Idle means last seen more than
// the lifetime ago: DatabaseSessionHandler::expired is
// last_activity < now - lifetime, so a session last seen exactly one
// lifetime ago is still valid.
func (s *Store) Load(ctx context.Context, r *http.Request) (*Session, error) {
	now := s.o.Now()
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" {
		hash := hashID(c.Value)
		row, ok, err := store.SessionByHash(ctx, s.db.Read(), hash)
		if err != nil {
			return nil, err
		}
		if ok && row.LastSeenAt >= now.Unix()-int64(s.o.Lifetime/time.Second) {
			sess := &Session{
				UserID:      row.UserID.V,
				AuthEpoch:   row.AuthEpoch,
				TwoFactorOK: row.TwoFactorOK,
				CreatedAt:   time.Unix(row.CreatedAt, 0).UTC(),
				LastSeenAt:  time.Unix(row.LastSeenAt, 0).UTC(),
				id:          c.Value,
				hash:        hash,
				token:       row.CSRFToken,
				data:        decodeData(row.Data),
				loaded:      true,
			}
			// Store::start: a session without a token gets one.
			if sess.token == "" {
				if sess.token, err = s.newToken(); err != nil {
					return nil, err
				}
			}
			return sess, nil
		}
	}
	return s.fresh(now)
}

func (s *Store) fresh(now time.Time) (*Session, error) {
	sess := &Session{CreatedAt: now.UTC(), LastSeenAt: now.UTC(), data: newData()}
	if err := s.rotate(sess); err != nil {
		return nil, err
	}
	return sess, nil
}

// rotate gives sess a new ID and CSRF token.
func (s *Store) rotate(sess *Session) error {
	id, err := secret.Token(s.o.Rand, idBytes)
	if err != nil {
		return fmt.Errorf("session: new id: %w", err)
	}
	token, err := s.newToken()
	if err != nil {
		return err
	}
	sess.id, sess.hash, sess.token = id, hashID(id), token
	return nil
}

func (s *Store) newToken() (string, error) {
	t, err := secret.Alphanumeric(s.o.Rand, tokenLength)
	if err != nil {
		return "", fmt.Errorf("session: new token: %w", err)
	}
	return t, nil
}

// Commit ages the flash data (Store::ageFlashData), saves the session and
// sets its cookie, as StartSession does for every response of a route with
// a session. A loaded session is updated, never inserted again, and the
// update writes neither user_id nor auth_epoch; a session created in this
// request is inserted as a guest's (only Login attaches a user). The update
// never clears a stored TwoFactorOK, so a request that loaded the session
// before the challenge passed cannot undo the pass by saving late (D58);
// nothing clears it on the same row: Login makes a new row and Invalidate
// deletes it. Every commit moves last_seen_at, as Laravel's database
// handler writes last_activity on every save.
func (s *Store) Commit(ctx context.Context, w http.ResponseWriter, sess *Session, https bool) error {
	now := s.o.Now()
	sess.data.age()
	data, err := sess.data.encode()
	if err != nil {
		return err
	}
	sess.LastSeenAt = now.UTC()
	row := store.SessionRow{
		IDHash:      sess.hash,
		TwoFactorOK: sess.TwoFactorOK,
		CSRFToken:   sess.token,
		Data:        data,
		CreatedAt:   sess.CreatedAt.Unix(),
		LastSeenAt:  now.Unix(),
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if sess.loaded {
			return store.UpdateSession(tx.Context(), tx, row)
		}
		return store.InsertSession(tx.Context(), tx, row)
	})
	if err != nil {
		return fmt.Errorf("session: commit: %w", err)
	}
	sess.loaded = true
	http.SetCookie(w, s.cookie(sess.id, now, https))
	return nil
}

// Login attaches a user inside the login's write transaction, as
// SessionGuard::login's regenerate(true) does: a new ID (the old row is
// deleted) and a new CSRF token (Store::regenerate calls regenerateToken),
// the data kept, two-factor not yet passed. The new row is inserted in tx,
// so Commit later updates it. authEpoch is the users row's epoch that the
// credential was checked against (D40, phase 4). If tx does not commit, sess
// is as it was.
func (s *Store) Login(tx *store.Tx, sess *Session, userID, authEpoch int64) error {
	ctx := tx.Context()
	before := *sess
	tx.OnRollback(func() { *sess = before })
	if sess.loaded {
		if err := store.DeleteSession(ctx, tx, sess.hash); err != nil {
			return err
		}
	}
	if err := s.rotate(sess); err != nil {
		return err
	}
	now := s.o.Now()
	sess.UserID, sess.AuthEpoch, sess.TwoFactorOK = userID, authEpoch, false
	sess.CreatedAt, sess.LastSeenAt = now.UTC(), now.UTC()
	data, err := sess.data.encode()
	if err != nil {
		return err
	}
	if err := store.InsertSession(ctx, tx, store.SessionRow{
		IDHash:     sess.hash,
		UserID:     store.Int{V: userID, Valid: true},
		AuthEpoch:  authEpoch,
		CSRFToken:  sess.token,
		Data:       data,
		CreatedAt:  now.Unix(),
		LastSeenAt: now.Unix(),
	}); err != nil {
		return err
	}
	sess.loaded = true
	return nil
}

// ErrEpochMoved is MoveEpoch's refusal: the session's row is not at the
// epoch just before the revocation (an earlier revocation made it stale) or
// is not signed in as sess.UserID.
var ErrEpochMoved = errors.New("session: the session is not at the epoch before the revocation")

// ErrGone is a change to a session whose row is no longer there: another
// request of the same browser renewed it, or it was deleted.
var ErrGone = errors.New("session: the session row is gone")

// Migrate is session()->migrate(true), inside the Write of the password step
// that calls for it: the row is replaced by one under a new ID, with the
// same CSRF token, data, user, epoch and two-factor pass, so a copy of the
// old cookie is worth nothing. A row that is gone is ErrGone and nothing is
// written: the second request of a double submit must not make a second
// signed-in session. If tx does not commit, sess keeps its old ID, so the
// response does not send a cookie that names no row.
func (s *Store) Migrate(tx *store.Tx, sess *Session) error {
	ctx := tx.Context()
	row, ok, err := store.SessionByHash(ctx, tx, sess.hash)
	if err != nil {
		return err
	}
	if !ok {
		return ErrGone
	}
	id, err := secret.Token(s.o.Rand, idBytes)
	if err != nil {
		return fmt.Errorf("session: new id: %w", err)
	}
	data, err := sess.data.encode()
	if err != nil {
		return err
	}
	if err := store.DeleteSession(ctx, tx, sess.hash); err != nil {
		return err
	}
	now := s.o.Now()
	row.IDHash, row.Data, row.CSRFToken, row.LastSeenAt = hashID(id), data, sess.token, now.Unix()
	row.TwoFactorOK = row.TwoFactorOK || sess.TwoFactorOK
	if err := store.InsertSession(ctx, tx, row); err != nil {
		return err
	}
	oldID, oldHash := sess.id, sess.hash
	tx.OnRollback(func() { sess.id, sess.hash = oldID, oldHash })
	sess.id, sess.hash = id, row.IDHash
	return nil
}

// MoveEpoch moves the acting session to the epoch a revocation returned,
// inside that revocation's Write (auth.Revoke's Keep), only from epoch-1:
// a session an earlier revocation killed is ErrEpochMoved and stays dead.
// Commit never writes auth_epoch, so this is the only way a signed-in
// session's epoch changes.
func (s *Store) MoveEpoch(tx *store.Tx, sess *Session, epoch int64) error {
	moved, err := store.SetSessionAuthEpoch(tx.Context(), tx, sess.hash, sess.UserID, epoch)
	if err != nil {
		return err
	}
	if !moved {
		_, ok, err := store.SessionByHash(tx.Context(), tx, sess.hash)
		if err != nil {
			return err
		}
		if !ok {
			return ErrGone
		}
		return ErrEpochMoved
	}
	sess.AuthEpoch = epoch
	return nil
}

// Invalidate is Store::invalidate (logout, kick): the old row is deleted
// and the session starts over with a new ID, a new token, no data and no
// user.
func (s *Store) Invalidate(ctx context.Context, sess *Session) error {
	if sess.loaded {
		if err := s.db.Write(ctx, func(tx *store.Tx) error {
			return store.DeleteSession(tx.Context(), tx, sess.hash)
		}); err != nil {
			return fmt.Errorf("session: invalidate: %w", err)
		}
	}
	now := s.o.Now()
	*sess = Session{CreatedAt: now.UTC(), LastSeenAt: now.UTC(), data: newData()}
	return s.rotate(sess)
}

// RegenerateToken is Store::regenerateToken. The random source failing
// is a panic, which the request's recover answers with a 500.
func (s *Store) RegenerateToken(sess *Session) {
	t, err := s.newToken()
	if err != nil {
		panic(err)
	}
	sess.token = t
}

func hashID(id string) []byte {
	h := sha256.Sum256([]byte(id))
	return h[:]
}
