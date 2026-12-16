package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// rememberTokenLength is Laravel's Str::random(60) remember token.
const rememberTokenLength = 60

// Revocation is what a revocation changes besides the epoch, mirroring
// User::revokeSessions($attributes, $everyDevice): everyDevice is
// CycleToken plus DeleteDevices.
type Revocation struct {
	// Password, when Valid, is the new password hash, written in the same
	// UPDATE. It is hashed before the Write.
	Password store.Text
	// Deactivate sets deactivated_at and deletes every sessions row of the
	// user (User::deactivate). Keep must be zero.
	Deactivate bool
	// CycleToken writes a new 60-character remember_token, so every remember
	// cookie dies.
	CycleToken bool
	// DeleteDevices deletes the user's remembered 2FA devices, except
	// Keep.DeviceHash when set.
	DeleteDevices bool
}

// Keep is what survives a revocation on the acting device: its session,
// moved to the new epoch, and its remembered 2FA device (the SHA-256 hex of
// its two_factor_remember cookie). The zero Keep keeps nothing.
type Keep struct {
	Session    *session.Session
	DeviceHash string
}

// Revoke is the only writer of users.session_epoch (archtest
// TestArch_OneEpochWriter): one UPDATE increments it and writes
// session_invalidated_at, updated_at and what r changes, inside the
// caller's Write. Every session signed in before it carries a lower epoch
// and dies at its next request, even within the same second; k.Session is
// moved to the returned epoch and lives on. A k.Session that an earlier
// revocation already made stale (its request passed the user-active check
// before that one committed) is session.ErrEpochMoved and the caller's
// Write rolls back, so it is never revived (D55).
func (s *Service) Revoke(ctx context.Context, tx *store.Tx, userID int64, r Revocation, k Keep) (int64, error) {
	if r.Deactivate && (k.Session != nil || k.DeviceHash != "") {
		return 0, errors.New("auth: a deactivation keeps no session or device")
	}
	// Moving another user's (or a guest's) session to this epoch could
	// revive a session an earlier revocation of its own user killed.
	if k.Session != nil && k.Session.UserID != userID {
		return 0, fmt.Errorf("auth: the kept session is user %d's, not user %d's", k.Session.UserID, userID)
	}
	now := s.o.Now()
	row := store.RevokeRow{Password: r.Password}
	if r.CycleToken {
		token, err := secret.Alphanumeric(s.o.Rand, rememberTokenLength)
		if err != nil {
			return 0, fmt.Errorf("auth: new remember token: %w", err)
		}
		row.RememberToken = store.NewText(token)
	}
	if r.Deactivate {
		row.DeactivatedAt = store.NewText(store.FormatTime(now))
	}
	epoch, err := store.RevokeUser(ctx, tx, userID, row, now)
	if err != nil {
		return 0, err
	}
	if r.DeleteDevices {
		if err := store.DeleteUserDevices(ctx, tx, userID, k.DeviceHash); err != nil {
			return 0, err
		}
	}
	if r.Deactivate {
		if err := store.DeleteUserSessions(ctx, tx, userID); err != nil {
			return 0, err
		}
	}
	if k.Session != nil {
		if err := s.o.Sessions.MoveEpoch(tx, k.Session, epoch); err != nil {
			return 0, fmt.Errorf("auth: keep the session of user %d: %w", userID, err)
		}
	}
	return epoch, nil
}

// Stale is EnsureUserActive's predicate: the user is deactivated, or the
// session was signed in before the user's latest revocation.
func Stale(sess *session.Session, u store.User) bool {
	return u.DeactivatedAt.Valid || sess.AuthEpoch < u.SessionEpoch
}
