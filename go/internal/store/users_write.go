package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Writers of the users table. Each is one statement; the rules around them
// (the last-admin guard, the epoch, hashing before the Write) live in auth.

// ErrNoUser is a write aimed at a users row that does not exist.
var ErrNoUser = errors.New("store: no such user")

const (
	// User::create: the given columns and both timestamps. Without a role
	// the column's default, 'member', applies.
	insertUserSQL = `INSERT INTO users (name, email, password, role, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?5)`
	insertUserDefaultRoleSQL = `INSERT INTO users (name, email, password, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?4)`
	// rehashPasswordIfRequired saves with timestamps. The hash that was
	// verified guards the row, so a password changed meanwhile stays.
	rehashPasswordSQL = `UPDATE users SET password = ?1, updated_at = ?2 WHERE id = ?3 AND password = ?4`
	// ensureRememberTokenIsSet: a token PHP's empty() calls empty (NULL, ""
	// or "0") is replaced, and only while it still is: a token another
	// request wrote meanwhile (a revocation's cycle) is never taken over.
	// updateRememberToken saves with timestamps off, so no updated_at.
	setRememberTokenIfEmptySQL = `UPDATE users SET remember_token = ?1
WHERE id = ?2 AND (remember_token IS NULL OR remember_token IN ('', '0'))`
	cycleRememberTokenSQL = `UPDATE users SET remember_token = ?1 WHERE id = ?2`
	// User::revokeSessions: the one statement that moves session_epoch
	// (archtest TestArch_OneEpochWriter), with session_invalidated_at,
	// updated_at and whatever the revocation changes.
	revokeUserSQL = `UPDATE users SET session_epoch = session_epoch + 1, session_invalidated_at = ?1, updated_at = ?1,
password = COALESCE(?2, password), remember_token = COALESCE(?3, remember_token),
deactivated_at = COALESCE(?4, deactivated_at) WHERE id = ?5 RETURNING session_epoch`
	// User::reactivate is $user->update(): nothing is written for a user
	// who is already active (the model is not dirty).
	reactivateUserSQL = `UPDATE users SET deactivated_at = NULL, updated_at = ?1 WHERE id = ?2 AND deactivated_at IS NOT NULL`
	// forceFill(['role' => ...])->save(): nothing is written when the role
	// is already that one.
	setUserRoleSQL       = `UPDATE users SET role = ?1, updated_at = ?2 WHERE id = ?3 AND role <> ?1`
	countActiveAdminsSQL = `SELECT count(*) FROM users WHERE role = 'admin' AND deactivated_at IS NULL`
	acceptInviteUserSQL  = `UPDATE users SET name = ?1, password = ?2, email_verified_at = ?3, updated_at = ?3 WHERE id = ?4`
	setRecoveryCodesSQL  = `UPDATE users SET two_factor_recovery_codes = ?1, updated_at = ?2 WHERE id = ?3`
	// TwoFactorService::enable leaves two_factor_secret alone; the
	// authenticator confirm sets it first, so a NULL secret here keeps it.
	enableTwoFactorSQL = `UPDATE users SET two_factor_method = ?1, two_factor_secret = COALESCE(?2, two_factor_secret),
two_factor_recovery_codes = ?3, two_factor_confirmed_at = ?4, updated_at = ?4 WHERE id = ?5`
	disableTwoFactorSQL = `UPDATE users SET two_factor_method = NULL, two_factor_secret = NULL, two_factor_recovery_codes = NULL,
two_factor_confirmed_at = NULL, updated_at = ?1 WHERE id = ?2`
	// The account form's forceFill()->save(): a NULL value keeps its column.
	updateUserProfileSQL = `UPDATE users SET name = COALESCE(?1, name), email = COALESCE(?2, email), updated_at = ?3
WHERE id = ?4`
	deleteUserSQL = `DELETE FROM users WHERE id = ?`
	// Every memory, trashed ones included: memories.user_id is ON DELETE
	// RESTRICT, so only a count of every row says whether a delete can
	// succeed (D49).
	userMemoryCountWithTrashedSQL = `SELECT count(*) FROM memories WHERE user_id = ?`
)

// InsertUser is User::create and returns the new id.
func InsertUser(ctx context.Context, tx *Tx, u NewUserRow, now time.Time) (int64, error) {
	var res sql.Result
	var err error
	if u.Role == "" {
		res, err = tx.ExecContext(ctx, insertUserDefaultRoleSQL, u.Name, u.Email, u.Password, FormatTime(now))
	} else {
		if _, err := ParseUserRole(string(u.Role)); err != nil {
			return 0, err
		}
		res, err = tx.ExecContext(ctx, insertUserSQL, u.Name, u.Email, u.Password, string(u.Role), FormatTime(now))
	}
	if err != nil {
		return 0, fmt.Errorf("store: insert user: %w", err)
	}
	return res.LastInsertId()
}

// UpdateUserProfile saves what a request changed of a user's name and email:
// a Text that is not Valid leaves its column, and with neither nothing is
// written, updated_at included.
func UpdateUserProfile(ctx context.Context, tx *Tx, id int64, name, email Text, now time.Time) error {
	if !name.Valid && !email.Valid {
		return nil
	}
	if _, err := tx.ExecContext(ctx, updateUserProfileSQL, name, email, FormatTime(now), id); err != nil {
		return fmt.Errorf("store: update profile of user %d: %w", id, err)
	}
	return nil
}

// RehashPassword replaces the password hash only while the row still holds
// oldHash, and reports whether it did.
func RehashPassword(ctx context.Context, tx *Tx, id int64, oldHash, newHash string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, rehashPasswordSQL, newHash, FormatTime(now), id, oldHash)
	if err != nil {
		return false, fmt.Errorf("store: rehash password of user %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetRememberTokenIfEmpty writes token when the stored remember_token is
// empty and reports whether it did (false also for a user that does not
// exist).
func SetRememberTokenIfEmpty(ctx context.Context, tx *Tx, id int64, token string) (bool, error) {
	res, err := tx.ExecContext(ctx, setRememberTokenIfEmptySQL, token, id)
	if err != nil {
		return false, fmt.Errorf("store: remember token of user %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CycleRememberToken is SessionGuard::cycleRememberToken on logout. It
// leaves updated_at alone, as updateRememberToken saves without timestamps.
func CycleRememberToken(ctx context.Context, tx *Tx, id int64, token string) error {
	return execUser(ctx, tx, id, "cycle remember token", cycleRememberTokenSQL, token, id)
}

// RevokeUser bumps session_epoch, writes session_invalidated_at and
// updated_at (now) and every Valid field of r, in one UPDATE, and returns
// the new epoch. Only auth.Revoke calls it.
func RevokeUser(ctx context.Context, tx *Tx, id int64, r RevokeRow, now time.Time) (int64, error) {
	var epoch int64
	err := tx.QueryRowContext(ctx, revokeUserSQL, FormatTime(now), r.Password, r.RememberToken, r.DeactivatedAt, id).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("store: revoke sessions of user %d: %w", id, ErrNoUser)
	}
	if err != nil {
		return 0, fmt.Errorf("store: revoke sessions of user %d: %w", id, err)
	}
	return epoch, nil
}

// ReactivateUser clears deactivated_at of a deactivated user.
func ReactivateUser(ctx context.Context, tx *Tx, id int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, reactivateUserSQL, FormatTime(now), id); err != nil {
		return fmt.Errorf("store: reactivate user %d: %w", id, err)
	}
	return nil
}

// SetUserRole writes a role that differs from the stored one.
func SetUserRole(ctx context.Context, tx *Tx, id int64, role UserRole, now time.Time) error {
	if _, err := ParseUserRole(string(role)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, setUserRoleSQL, string(role), FormatTime(now), id); err != nil {
		return fmt.Errorf("store: set role of user %d: %w", id, err)
	}
	return nil
}

// CountActiveAdmins counts the active admins. It takes a Tx because the
// last-admin guard must count inside the Write that changes the row (a
// SQLite write transaction is what lockForUpdate was).
func CountActiveAdmins(ctx context.Context, tx *Tx) (int, error) {
	var n int
	if err := tx.QueryRowContext(ctx, countActiveAdminsSQL).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count active admins: %w", err)
	}
	return n, nil
}

// AcceptInviteUser is UserInviteService::accept's forceFill and save: the
// chosen name and password hash, email_verified_at and updated_at.
func AcceptInviteUser(ctx context.Context, tx *Tx, id int64, name, hash string, now time.Time) error {
	return execUser(ctx, tx, id, "accept invite", acceptInviteUserSQL, name, hash, FormatTime(now), id)
}

// SetRecoveryCodes stores the sealed recovery codes.
func SetRecoveryCodes(ctx context.Context, tx *Tx, id int64, sealed string, now time.Time) error {
	return execUser(ctx, tx, id, "set recovery codes", setRecoveryCodesSQL, sealed, FormatTime(now), id)
}

// EnableTwoFactor is TwoFactorService::enable: method, codes and
// confirmed_at, and the sealed secret when it is Valid.
func EnableTwoFactor(ctx context.Context, tx *Tx, id int64, m TwoFactorMethod, secret, codes Text, now time.Time) error {
	if _, err := ParseTwoFactorMethod(string(m)); err != nil {
		return err
	}
	return execUser(ctx, tx, id, "enable two-factor", enableTwoFactorSQL, string(m), secret, codes, FormatTime(now), id)
}

// DisableTwoFactor clears the four two-factor columns (TwoFactorService::
// disable; the caller deletes the remembered devices).
func DisableTwoFactor(ctx context.Context, tx *Tx, id int64, now time.Time) error {
	return execUser(ctx, tx, id, "disable two-factor", disableTwoFactorSQL, FormatTime(now), id)
}

// DeleteUser removes a users row. Its invites, devices and upload sessions
// go with it (ON DELETE CASCADE); a memory row makes it fail (RESTRICT).
func DeleteUser(ctx context.Context, tx *Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, deleteUserSQL, id); err != nil {
		return fmt.Errorf("store: delete user %d: %w", id, err)
	}
	return nil
}

// UserMemoryCount counts every memory of a user, trashed ones included.
func UserMemoryCount(ctx context.Context, q Querier, id int64) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, userMemoryCountWithTrashedSQL, id).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count memories of user %d: %w", id, err)
	}
	return n, nil
}

// execUser runs an UPDATE of one users row and fails with ErrNoUser when
// no row has that id.
func execUser(ctx context.Context, tx *Tx, id int64, what, query string, args ...any) error {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: %s of user %d: %w", what, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: %s of user %d: %w", what, id, err)
	}
	if n == 0 {
		return fmt.Errorf("store: %s of user %d: %w", what, id, ErrNoUser)
	}
	return nil
}
