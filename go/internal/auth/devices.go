package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// Remembered devices (TwoFactorService, TwoFactorConfigService): a device
// that passed the challenge with "remember" set may skip it for N days. The
// browser holds a random 64-character token in DeviceCookie; the table
// holds its SHA-256 hex.

// rememberDaysSetting is TwoFactorConfigService::SETTING_KEY.
const rememberDaysSetting = "two_factor_remember_days"

// deviceTokenLength is Str::random(64).
const deviceTokenLength = 64

// DeviceHash is how a device token is stored: hash('sha256', $token),
// lowercase hex.
func DeviceHash(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

// RememberDays is TwoFactorConfigService::rememberDays: the admin's
// app_settings.two_factor_remember_days when it is set and not "", read as
// PHP's (int) cast, else KLOG_TWO_FACTOR_REMEMBER_DAYS. A failed read is
// logged and falls back to the config value, as PHP's catch does.
func (s *Service) RememberDays(ctx context.Context) int {
	v, ok, err := store.Setting(ctx, s.o.DB.Read(), rememberDaysSetting)
	if err != nil {
		s.o.Logger.WarnContext(ctx, "auth: reading the remember days failed, using the configured default", "error", err)
	}
	if err != nil || !ok || v == "" {
		return s.o.DefaultRememberDays
	}
	return int(sanitize.PHPInt(v))
}

// SaveRememberDays is TwoFactorConfigService::saveRememberDays: days held
// to 1 to 365, stored as a decimal string. Devices already remembered keep
// their expiry.
func (s *Service) SaveRememberDays(ctx context.Context, days int) error {
	value := store.NewText(strconv.Itoa(min(max(days, 1), 365)))
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, rememberDaysSetting, value, s.o.Now())
	})
}

// RememberDevice is TwoFactorService::generateRememberToken: a new device
// row expiring RememberDays from now, and the token for DeviceCookie.
// Earlier devices stay valid. days is the cookie's lifetime.
func (s *Service) RememberDevice(ctx context.Context, userID int64) (token string, days int, err error) {
	token, err = secret.Alphanumeric(s.o.Rand, deviceTokenLength)
	if err != nil {
		return "", 0, err
	}
	days = s.RememberDays(ctx)
	now := s.o.Now()
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return store.InsertDevice(tx.Context(), tx, userID, DeviceHash(token), now.AddDate(0, 0, days), now)
	})
	if err != nil {
		return "", 0, err
	}
	return token, days, nil
}

// CheckRememberedDevice is TwoFactorService::verifyRememberToken: a device
// of this user with the token's hash whose expires_at is after now, which
// then gets last_used_at and updated_at. An empty token, or "0" (PHP's
// falsy string), is none.
func (s *Service) CheckRememberedDevice(ctx context.Context, userID int64, token string) (bool, error) {
	if token == "" || token == "0" {
		return false, nil
	}
	now := s.o.Now()
	d, ok, err := store.DeviceByHash(ctx, s.o.DB.Read(), userID, DeviceHash(token), now)
	if err != nil || !ok {
		return false, err
	}
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return store.TouchDevice(tx.Context(), tx, d.ID, now)
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// PruneExpiredDevices is TwoFactorService::pruneExpiredRememberedDevices:
// every device whose expires_at is at or before now. It returns how many
// went.
func (s *Service) PruneExpiredDevices(ctx context.Context) (int64, error) {
	var n int64
	err := s.o.DB.Write(ctx, func(tx *store.Tx) (err error) {
		n, err = store.DeleteExpiredDevices(tx.Context(), tx, s.o.Now())
		return err
	})
	return n, err
}
