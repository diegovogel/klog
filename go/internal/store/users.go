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
)

// UserByID is User::find($id).
func UserByID(ctx context.Context, q Querier, id int64) (User, bool, error) {
	return scanUser(q.QueryRowContext(ctx, userByIDSQL, id), fmt.Sprintf("user %d", id))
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
