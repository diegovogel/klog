package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The kv table holds what Laravel kept in its cache: counters, emailed codes,
// markers and statuses (architecture 5.1, 8.1, 11). An expired row reads as
// absent and is deleted by the 04:30 housekeeping. Nothing here is cached in
// memory: a test fixture or a restart sees every row. No error names a key:
// a limiter's can hold what a visitor typed, and errors are mailed.

const (
	getKVSQL           = `SELECT value FROM kv WHERE key = ? AND (expires_at IS NULL OR expires_at > ?)`
	putKVSQL           = `INSERT INTO kv (key, value, expires_at) VALUES (?1, ?2, ?3) ON CONFLICT (key) DO UPDATE SET value = ?2, expires_at = ?3`
	addKVSQL           = `INSERT INTO kv (key, value, expires_at) VALUES (?1, ?2, ?3) ON CONFLICT (key) DO UPDATE SET value = ?2, expires_at = ?3 WHERE kv.expires_at IS NOT NULL AND kv.expires_at <= ?4`
	deleteKVSQL        = `DELETE FROM kv WHERE key = ?`
	deleteExpiredKVSQL = `DELETE FROM kv WHERE expires_at IS NOT NULL AND expires_at <= ?`
)

// expiry is the stored expires_at: NULL for never (a zero time).
func expiry(at time.Time) sql.Null[int64] {
	if at.IsZero() {
		return sql.Null[int64]{}
	}
	return sql.Null[int64]{V: at.Unix(), Valid: true}
}

// GetKV returns the live value under key.
func GetKV(ctx context.Context, q Querier, key string, now time.Time) (string, bool, error) {
	var v string
	err := q.QueryRowContext(ctx, getKVSQL, key, now.Unix()).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: kv: %w", err)
	}
	return v, true, nil
}

// PutKV stores value under key until expires (zero: never), replacing any
// row (Laravel's Cache::put).
func PutKV(ctx context.Context, tx *Tx, key, value string, expires time.Time) error {
	if _, err := tx.ExecContext(ctx, putKVSQL, key, value, expiry(expires)); err != nil {
		return fmt.Errorf("store: kv put: %w", err)
	}
	return nil
}

// AddKV stores value under key only when no live row is there, and reports
// whether it did (Laravel's Cache::add). An expired row is replaced.
func AddKV(ctx context.Context, tx *Tx, key, value string, expires, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, addKVSQL, key, value, expiry(expires), now.Unix())
	if err != nil {
		return false, fmt.Errorf("store: kv add: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// DeleteKV removes key.
func DeleteKV(ctx context.Context, tx *Tx, key string) error {
	if _, err := tx.ExecContext(ctx, deleteKVSQL, key); err != nil {
		return fmt.Errorf("store: kv delete: %w", err)
	}
	return nil
}

// DeleteExpiredKV removes every expired row and returns how many.
func DeleteExpiredKV(ctx context.Context, tx *Tx, now time.Time) (int64, error) {
	res, err := tx.ExecContext(ctx, deleteExpiredKVSQL, now.Unix())
	if err != nil {
		return 0, fmt.Errorf("store: kv expiry: %w", err)
	}
	return res.RowsAffected()
}
