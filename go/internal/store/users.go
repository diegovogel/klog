package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Readers of the users table.

const (
	userByIDSQL = `SELECT id, name, email, email_verified_at, password, remember_token, created_at, updated_at,
two_factor_method, two_factor_secret, two_factor_recovery_codes, two_factor_confirmed_at, role, deactivated_at,
session_invalidated_at, session_epoch FROM users WHERE id = ? LIMIT 1`
	// Eloquent's where('email', $email) on SQLite: the column's BINARY
	// collation, so the comparison is exact and case-sensitive.
	userByEmailSQL = `SELECT id, name, email, email_verified_at, password, remember_token, created_at, updated_at,
two_factor_method, two_factor_secret, two_factor_recovery_codes, two_factor_confirmed_at, role, deactivated_at,
session_invalidated_at, session_epoch FROM users WHERE email = ? LIMIT 1`
	// The search page's author list: every user, deactivated ones included.
	usersByNameSQL = `SELECT id, name FROM users ORDER BY name, id`
	// The settings page's user table, with each user's one invite
	// (user_invites is unique on user_id).
	settingsUsersSQL = `SELECT u.id, u.name, u.email, u.role, u.deactivated_at, i.id IS NOT NULL, i.accepted_at
FROM users u LEFT JOIN user_invites i ON i.user_id = u.id ORDER BY u.name, u.id`
	// User::emailTaken. NOCASE folds the ASCII letters only.
	emailTakenSQL = `SELECT EXISTS (SELECT 1 FROM users WHERE email = ?1 COLLATE NOCASE AND id <> ?2)`
	// getUserEmailsInOrder(): an active user with no pending invite.
	mayGetErrorMailSQL = `SELECT EXISTS (SELECT 1 FROM users u WHERE u.email = ?1 AND u.deactivated_at IS NULL
AND NOT EXISTS (SELECT 1 FROM user_invites i WHERE i.user_id = u.id AND i.accepted_at IS NULL))`
	errorMailRecipientsSQL = `SELECT u.email FROM users u WHERE u.deactivated_at IS NULL
AND NOT EXISTS (SELECT 1 FROM user_invites i WHERE i.user_id = u.id AND i.accepted_at IS NULL) ORDER BY u.id`
)

// UserByID is User::find($id).
func UserByID(ctx context.Context, q Querier, id int64) (User, bool, error) {
	return scanUser(q.QueryRowContext(ctx, userByIDSQL, id), fmt.Sprintf("user %d", id))
}

// UserName is a user as the author filter lists it.
type UserName struct {
	ID   int64
	Name string
}

// UsersByName is User::query()->orderBy('name')->get(), names and ids only.
func UsersByName(ctx context.Context, q Querier) ([]UserName, error) {
	return queryRows(ctx, q, "users by name", usersByNameSQL, func(r rowScanner) (u UserName, err error) {
		err = r.Scan(&u.ID, &u.Name)
		return u, err
	})
}

// SettingsUser is a user as the settings page's table lists it.
type SettingsUser struct {
	ID               int64
	Name, Email      string
	Role             UserRole
	DeactivatedAt    Text
	Invited          bool // has an invite row
	InviteAcceptedAt Text
}

// SettingsUsers is User::query()->with('invite')->orderBy('name')->get().
func SettingsUsers(ctx context.Context, q Querier) ([]SettingsUser, error) {
	return queryRows(ctx, q, "users for settings", settingsUsersSQL, func(r rowScanner) (u SettingsUser, err error) {
		var role string
		if err = r.Scan(&u.ID, &u.Name, &u.Email, &role, &u.DeactivatedAt, &u.Invited, &u.InviteAcceptedAt); err != nil {
			return u, err
		}
		u.Role, err = ParseUserRole(role)
		return u, err
	})
}

// EmailTaken reports whether a user other than exceptID has email, ASCII
// letters compared without case: two accounts must not share a mailbox.
func EmailTaken(ctx context.Context, q Querier, email string, exceptID int64) (bool, error) {
	var taken bool
	if err := q.QueryRowContext(ctx, emailTakenSQL, email, exceptID).Scan(&taken); err != nil {
		return false, fmt.Errorf("store: email taken: %w", err)
	}
	return taken, nil
}

// MayGetErrorMail reports whether email is, byte for byte, the address of a
// user who is not deactivated and has no unaccepted invite.
func MayGetErrorMail(ctx context.Context, q Querier, email string) (bool, error) {
	var ok bool
	if err := q.QueryRowContext(ctx, mayGetErrorMailSQL, email).Scan(&ok); err != nil {
		return false, fmt.Errorf("store: error mail recipient: %w", err)
	}
	return ok, nil
}

// ErrorMailRecipients is MaintainerResolverService::getUserEmailsInOrder:
// the addresses error mail may fall back to, the oldest user first.
func ErrorMailRecipients(ctx context.Context, q Querier) ([]string, error) {
	return queryRows(ctx, q, "error mail recipients", errorMailRecipientsSQL, func(r rowScanner) (email string, err error) {
		err = r.Scan(&email)
		return email, err
	})
}

// UserByEmail is User::where('email', $email)->first().
func UserByEmail(ctx context.Context, q Querier, email string) (User, bool, error) {
	return scanUser(q.QueryRowContext(ctx, userByEmailSQL, email), "user by email")
}

func scanUser(row rowScanner, what string) (User, bool, error) {
	var u User
	var role string
	err := row.Scan(&u.ID, &u.Name, &u.Email, &u.EmailVerifiedAt, &u.Password, &u.RememberToken, &u.CreatedAt,
		&u.UpdatedAt, &u.TwoFactorMethod, &u.TwoFactorSecret, &u.TwoFactorRecoveryCodes, &u.TwoFactorConfirmedAt,
		&role, &u.DeactivatedAt, &u.SessionInvalidatedAt, &u.SessionEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, false, nil
	}
	if err != nil {
		return User{}, false, fmt.Errorf("store: %s: %w", what, err)
	}
	if u.Role, err = ParseUserRole(role); err != nil {
		return User{}, false, fmt.Errorf("store: %s: %w", what, err)
	}
	return u, true, nil
}
