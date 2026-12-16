package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The user_invites table (UserInviteService, architecture 5.5).

const (
	insertInviteSQL = `INSERT INTO user_invites (user_id, token, expires_at, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?4) RETURNING id`
	inviteByTokenSQL = `SELECT id, user_id, token, expires_at, accepted_at, created_at, updated_at
FROM user_invites WHERE token = ? LIMIT 1`
	inviteByUserSQL = `SELECT id, user_id, token, expires_at, accepted_at, created_at, updated_at
FROM user_invites WHERE user_id = ? LIMIT 1`
	// The accept's atomic claim. Eloquent's builder update adds updated_at.
	// Expiry is checked before, when the token is looked up, as in PHP.
	claimInviteSQL     = `UPDATE user_invites SET accepted_at = ?1, updated_at = ?1 WHERE id = ?2 AND accepted_at IS NULL`
	deleteInviteSQL    = `DELETE FROM user_invites WHERE id = ?`
	inviteSequencesSQL = `SELECT (SELECT seq FROM sqlite_sequence WHERE name = 'users'),
(SELECT seq FROM sqlite_sequence WHERE name = 'user_invites')`
	// The undo of a failed invite send: only the invite this request wrote,
	// still unaccepted, and only the stub user it wrote, still unchanged.
	undoInviteSQL     = `DELETE FROM user_invites WHERE id = ?1 AND token = ?2 AND accepted_at IS NULL`
	undoInviteUserSQL = `DELETE FROM users WHERE id = ?1 AND password = ?2`
	// Checked before the invite goes: deleting the user first would take the
	// invite with it (ON DELETE CASCADE) whatever its state.
	undoInviteStubSQL = `SELECT EXISTS (SELECT 1 FROM users WHERE id = ?1 AND password = ?2)`
	// The sequence goes back to what it was only when no row took a higher
	// id meanwhile (D35); a table that had no sequence row loses it again.
	restoreUsersSequenceSQL = `UPDATE sqlite_sequence SET seq = ?1
WHERE name = 'users' AND NOT EXISTS (SELECT 1 FROM users WHERE id > ?1)`
	restoreInvitesSequenceSQL = `UPDATE sqlite_sequence SET seq = ?1
WHERE name = 'user_invites' AND NOT EXISTS (SELECT 1 FROM user_invites WHERE id > ?1)`
	dropUsersSequenceSQL   = `DELETE FROM sqlite_sequence WHERE name = 'users' AND NOT EXISTS (SELECT 1 FROM users)`
	dropInvitesSequenceSQL = `DELETE FROM sqlite_sequence WHERE name = 'user_invites' AND NOT EXISTS (SELECT 1 FROM user_invites)`
	expiredInvitesSQL      = `SELECT id, user_id, token, expires_at, accepted_at, created_at, updated_at
FROM user_invites WHERE accepted_at IS NULL AND expires_at < ? ORDER BY id`
)

// InsertInvite is UserInvite::create.
func InsertInvite(ctx context.Context, tx *Tx, userID int64, token string, expires, now time.Time) (UserInvite, error) {
	inv := UserInvite{UserID: userID, Token: token, ExpiresAt: FormatTime(expires),
		CreatedAt: NewText(FormatTime(now)), UpdatedAt: NewText(FormatTime(now))}
	if err := tx.QueryRowContext(ctx, insertInviteSQL, userID, token, inv.ExpiresAt, inv.CreatedAt).Scan(&inv.ID); err != nil {
		return UserInvite{}, fmt.Errorf("store: insert invite for user %d: %w", userID, err)
	}
	return inv, nil
}

// InviteByToken is UserInvite::findByToken.
func InviteByToken(ctx context.Context, q Querier, token string) (UserInvite, bool, error) {
	return scanInvite(q.QueryRowContext(ctx, inviteByTokenSQL, token), "invite by token")
}

// InviteByUser is $user->invite.
func InviteByUser(ctx context.Context, q Querier, userID int64) (UserInvite, bool, error) {
	return scanInvite(q.QueryRowContext(ctx, inviteByUserSQL, userID), fmt.Sprintf("invite of user %d", userID))
}

func scanInvite(row *sql.Row, what string) (UserInvite, bool, error) {
	var i UserInvite
	err := row.Scan(&i.ID, &i.UserID, &i.Token, &i.ExpiresAt, &i.AcceptedAt, &i.CreatedAt, &i.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UserInvite{}, false, nil
	}
	if err != nil {
		return UserInvite{}, false, fmt.Errorf("store: %s: %w", what, err)
	}
	return i, true, nil
}

// ClaimInvite marks an unaccepted invite accepted and reports whether this
// call did (0 rows: another accept won).
func ClaimInvite(ctx context.Context, tx *Tx, id int64, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, claimInviteSQL, FormatTime(now), id)
	if err != nil {
		return false, fmt.Errorf("store: claim invite %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteInvite removes one invite.
func DeleteInvite(ctx context.Context, tx *Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, deleteInviteSQL, id); err != nil {
		return fmt.Errorf("store: delete invite %d: %w", id, err)
	}
	return nil
}

// InviteSequences reads the AUTOINCREMENT sequences of users and
// user_invites; 0 means the table has no sequence row yet.
func InviteSequences(ctx context.Context, q Querier) (users, invites int64, err error) {
	var u, i sql.Null[int64]
	if err := q.QueryRowContext(ctx, inviteSequencesSQL).Scan(&u, &i); err != nil {
		return 0, 0, fmt.Errorf("store: invite sequences: %w", err)
	}
	return u.V, i.V, nil
}

// UndoInvite deletes the invite and its user only while the user still has
// the stub password hash and the invite still has token and is unaccepted,
// and reports whether both went. When either changed, nothing is deleted.
func UndoInvite(ctx context.Context, tx *Tx, inviteID int64, token string, userID int64, stubHash string) (bool, error) {
	var stub bool
	if err := tx.QueryRowContext(ctx, undoInviteStubSQL, userID, stubHash).Scan(&stub); err != nil {
		return false, fmt.Errorf("store: undo invited user %d: %w", userID, err)
	}
	if !stub {
		return false, nil
	}
	res, err := tx.ExecContext(ctx, undoInviteSQL, inviteID, token)
	if err != nil {
		return false, fmt.Errorf("store: undo invite %d: %w", inviteID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	res, err = tx.ExecContext(ctx, undoInviteUserSQL, userID, stubHash)
	if err != nil {
		return false, fmt.Errorf("store: undo invited user %d: %w", userID, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RestoreInviteSequences puts back the sequences InviteSequences read, each
// only when no row of its table has a higher id.
func RestoreInviteSequences(ctx context.Context, tx *Tx, users, invites int64) error {
	var err error
	if users == 0 {
		_, err = tx.ExecContext(ctx, dropUsersSequenceSQL)
	} else {
		_, err = tx.ExecContext(ctx, restoreUsersSequenceSQL, users)
	}
	if err != nil {
		return fmt.Errorf("store: restore the users sequence: %w", err)
	}
	if invites == 0 {
		_, err = tx.ExecContext(ctx, dropInvitesSequenceSQL)
	} else {
		_, err = tx.ExecContext(ctx, restoreInvitesSequenceSQL, invites)
	}
	if err != nil {
		return fmt.Errorf("store: restore the user_invites sequence: %w", err)
	}
	return nil
}

// ExpiredInvites are the unaccepted invites whose expires_at is before now.
func ExpiredInvites(ctx context.Context, q Querier, now time.Time) ([]UserInvite, error) {
	rows, err := q.QueryContext(ctx, expiredInvitesSQL, FormatTime(now))
	if err != nil {
		return nil, fmt.Errorf("store: expired invites: %w", err)
	}
	defer rows.Close()
	var out []UserInvite
	for rows.Next() {
		var i UserInvite
		if err := rows.Scan(&i.ID, &i.UserID, &i.Token, &i.ExpiresAt, &i.AcceptedAt, &i.CreatedAt, &i.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: expired invites: %w", err)
		}
		out = append(out, i)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: expired invites: %w", err)
	}
	return out, nil
}
