package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// App settings are the app_settings rows, a port of App\Models\AppSetting.

const (
	getSettingSQL = `SELECT value FROM app_settings WHERE key = ?`
	// updateOrCreate: a new key is inserted with both timestamps; an existing
	// one is updated only when its value changes, because Eloquent saves
	// nothing (updated_at included) for a model that is not dirty.
	setSettingSQL = `INSERT INTO app_settings (key, value, created_at, updated_at) VALUES (?1, ?2, ?3, ?3)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
WHERE app_settings.value IS NOT excluded.value`
)

// Setting returns the value of key. ok is false when there is no row or its
// value is NULL: AppSetting::getValue returns `value ?? $default`, so both
// read as the caller's default.
func Setting(ctx context.Context, q Querier, key string) (value string, ok bool, err error) {
	var v sql.Null[string]
	err = q.QueryRowContext(ctx, getSettingSQL, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: setting %q: %w", key, err)
	}
	return v.V, v.Valid, nil
}

// SettingOr is AppSetting::getValue($key, $default).
func SettingOr(ctx context.Context, q Querier, key, def string) (string, error) {
	v, ok, err := Setting(ctx, q, key)
	if err != nil || !ok {
		return def, err
	}
	return v, nil
}

// SetSetting is AppSetting::setValue: one row per key, value NULL when
// value is not Valid.
func SetSetting(ctx context.Context, tx *Tx, key string, value sql.Null[string], now time.Time) error {
	if _, err := tx.ExecContext(ctx, setSettingSQL, key, value, FormatTime(now)); err != nil {
		return fmt.Errorf("store: set setting %q: %w", key, err)
	}
	return nil
}
