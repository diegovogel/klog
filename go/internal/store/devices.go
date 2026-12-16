package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The two_factor_remembered_devices table (TwoFactorService, architecture
// 5.4): one row per device that may skip the challenge, keyed by the
// SHA-256 hex of its two_factor_remember cookie.

const (
	insertDeviceSQL = `INSERT INTO two_factor_remembered_devices (user_id, token_hash, expires_at, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?4)`
	// verifyRememberToken: scoped to the user and still live.
	deviceByHashSQL = `SELECT id, user_id, token_hash, expires_at, last_used_at, created_at, updated_at
FROM two_factor_remembered_devices WHERE user_id = ?1 AND token_hash = ?2 AND expires_at > ?3 LIMIT 1`
	// $device->update(['last_used_at' => now()]) also writes updated_at.
	touchDeviceSQL       = `UPDATE two_factor_remembered_devices SET last_used_at = ?1, updated_at = ?1 WHERE id = ?2`
	deleteUserDevicesSQL = `DELETE FROM two_factor_remembered_devices WHERE user_id = ?`
	// Log out other devices keeps the device the request came from.
	deleteUserDevicesExceptSQL = `DELETE FROM two_factor_remembered_devices WHERE user_id = ?1 AND token_hash != ?2`
	deleteExpiredDevicesSQL    = `DELETE FROM two_factor_remembered_devices WHERE expires_at <= ?`
)

// InsertDevice is $user->rememberedDevices()->create(...).
func InsertDevice(ctx context.Context, tx *Tx, userID int64, tokenHash string, expires, now time.Time) error {
	if _, err := tx.ExecContext(ctx, insertDeviceSQL, userID, tokenHash, FormatTime(expires), FormatTime(now)); err != nil {
		return fmt.Errorf("store: insert remembered device of user %d: %w", userID, err)
	}
	return nil
}

// DeviceByHash finds the user's device with this token hash whose
// expires_at is after now.
func DeviceByHash(ctx context.Context, q Querier, userID int64, tokenHash string, now time.Time) (Device, bool, error) {
	var d Device
	err := q.QueryRowContext(ctx, deviceByHashSQL, userID, tokenHash, FormatTime(now)).Scan(&d.ID, &d.UserID, &d.TokenHash,
		&d.ExpiresAt, &d.LastUsedAt, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, false, nil
	}
	if err != nil {
		return Device{}, false, fmt.Errorf("store: remembered device of user %d: %w", userID, err)
	}
	return d, true, nil
}

// TouchDevice writes last_used_at and updated_at.
func TouchDevice(ctx context.Context, tx *Tx, id int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, touchDeviceSQL, FormatTime(now), id); err != nil {
		return fmt.Errorf("store: touch remembered device %d: %w", id, err)
	}
	return nil
}

// DeleteUserDevices removes the user's devices, except the one whose token
// hash is exceptHash ("" keeps none).
func DeleteUserDevices(ctx context.Context, tx *Tx, userID int64, exceptHash string) error {
	var err error
	if exceptHash == "" {
		_, err = tx.ExecContext(ctx, deleteUserDevicesSQL, userID)
	} else {
		_, err = tx.ExecContext(ctx, deleteUserDevicesExceptSQL, userID, exceptHash)
	}
	if err != nil {
		return fmt.Errorf("store: delete remembered devices of user %d: %w", userID, err)
	}
	return nil
}

// DeleteExpiredDevices is pruneExpiredRememberedDevices: every device whose
// expires_at is at or before now. It returns how many went.
func DeleteExpiredDevices(ctx context.Context, tx *Tx, now time.Time) (int64, error) {
	res, err := tx.ExecContext(ctx, deleteExpiredDevicesSQL, FormatTime(now))
	if err != nil {
		return 0, fmt.Errorf("store: delete expired remembered devices: %w", err)
	}
	return res.RowsAffected()
}
