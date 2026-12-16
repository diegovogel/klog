package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// The sessions table (architecture 5.1, 5.2): one row per session, keyed by
// the SHA-256 of the cookie value. Timestamps are Unix seconds. Only package
// session calls these.

const (
	sessionByHashSQL = `SELECT id_hash, user_id, auth_epoch, two_factor_ok, csrf_token, data, created_at, last_seen_at
FROM sessions WHERE id_hash = ?`
	insertSessionSQL = `INSERT INTO sessions (id_hash, user_id, auth_epoch, two_factor_ok, csrf_token, data, created_at, last_seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	// Never user_id or auth_epoch: only a login sets them (a fresh row) and
	// only a revocation moves the epoch, so a slow request saving late
	// cannot put an old value back (5.2). two_factor_ok only rises: a
	// request that loaded the session before the challenge passed cannot
	// clear the pass when it saves late (D58). Only a new row (login) or a
	// deleted one (logout, kick) starts it over.
	updateSessionSQL         = `UPDATE sessions SET csrf_token = ?, data = ?, two_factor_ok = MAX(two_factor_ok, ?), last_seen_at = ? WHERE id_hash = ?`
	deleteSessionSQL         = `DELETE FROM sessions WHERE id_hash = ?`
	deleteUserSessionsSQL    = `DELETE FROM sessions WHERE user_id = ?`
	deleteExpiredSessionsSQL = `DELETE FROM sessions WHERE last_seen_at <= ?`
	// A revocation moves the acting session to the new epoch (auth.Revoke),
	// only from the epoch just before it.
	setSessionAuthEpochSQL = `UPDATE sessions SET auth_epoch = ?1 WHERE id_hash = ?2 AND auth_epoch = ?1 - 1 AND user_id = ?3`
)

// SessionRow is a sessions row. UserID is NULL for a guest.
type SessionRow struct {
	IDHash                []byte
	UserID                Int
	AuthEpoch             int64
	TwoFactorOK           bool
	CSRFToken             string
	Data                  string
	CreatedAt, LastSeenAt int64
}

// SessionByHash reads the row with this id hash.
func SessionByHash(ctx context.Context, q Querier, idHash []byte) (SessionRow, bool, error) {
	var r SessionRow
	err := q.QueryRowContext(ctx, sessionByHashSQL, idHash).Scan(&r.IDHash, &r.UserID, &r.AuthEpoch, &r.TwoFactorOK,
		&r.CSRFToken, &r.Data, &r.CreatedAt, &r.LastSeenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SessionRow{}, false, nil
	}
	if err != nil {
		return SessionRow{}, false, fmt.Errorf("store: session: %w", err)
	}
	return r, true, nil
}

// InsertSession inserts a new row.
func InsertSession(ctx context.Context, tx *Tx, r SessionRow) error {
	if _, err := tx.ExecContext(ctx, insertSessionSQL, r.IDHash, r.UserID, r.AuthEpoch, r.TwoFactorOK, r.CSRFToken,
		r.Data, r.CreatedAt, r.LastSeenAt); err != nil {
		return fmt.Errorf("store: insert session: %w", err)
	}
	return nil
}

// UpdateSession saves csrf_token, data, two_factor_ok and last_seen_at of
// the row with r.IDHash; a stored two_factor_ok that is set stays set
// whatever r says (D58). A row that is gone (logged out or deactivated
// meanwhile) stays gone.
func UpdateSession(ctx context.Context, tx *Tx, r SessionRow) error {
	if _, err := tx.ExecContext(ctx, updateSessionSQL, r.CSRFToken, r.Data, r.TwoFactorOK, r.LastSeenAt, r.IDHash); err != nil {
		return fmt.Errorf("store: update session: %w", err)
	}
	return nil
}

// DeleteSession removes one row.
func DeleteSession(ctx context.Context, tx *Tx, idHash []byte) error {
	if _, err := tx.ExecContext(ctx, deleteSessionSQL, idHash); err != nil {
		return fmt.Errorf("store: delete session: %w", err)
	}
	return nil
}

// DeleteUserSessions removes every session of a user (User::deactivate on
// the database session driver).
func DeleteUserSessions(ctx context.Context, tx *Tx, userID int64) error {
	if _, err := tx.ExecContext(ctx, deleteUserSessionsSQL, userID); err != nil {
		return fmt.Errorf("store: delete sessions of user %d: %w", userID, err)
	}
	return nil
}

// DeleteExpiredSessions removes the rows last seen at or before `before`
// (now minus the lifetime), as DatabaseSessionHandler::gc deletes
// last_activity <= time() - lifetime, and returns how many.
func DeleteExpiredSessions(ctx context.Context, tx *Tx, before int64) (int64, error) {
	res, err := tx.ExecContext(ctx, deleteExpiredSessionsSQL, before)
	if err != nil {
		return 0, fmt.Errorf("store: delete expired sessions: %w", err)
	}
	return res.RowsAffected()
}

// SetSessionAuthEpoch moves one session to epoch, inside the revocation's
// Write, and reports whether it did: only a row of userID at epoch-1
// moves. Only session.Store.MoveEpoch calls it.
func SetSessionAuthEpoch(ctx context.Context, tx *Tx, idHash []byte, userID, epoch int64) (bool, error) {
	res, err := tx.ExecContext(ctx, setSessionAuthEpochSQL, epoch, idHash, userID)
	if err != nil {
		return false, fmt.Errorf("store: move session epoch: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: move session epoch: %w", err)
	}
	return n == 1, nil
}
