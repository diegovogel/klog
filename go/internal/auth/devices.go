package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"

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
// PHP's (int) cast, else KLOG_TWO_FACTOR_REMEMBER_DAYS. PHP falls back to
// the config value when the read fails; so does this, and it returns that
// error too, for the caller to log. days is always the value to use.
func (s *Service) RememberDays(ctx context.Context) (days int, err error) {
	v, ok, err := store.Setting(ctx, s.o.DB.Read(), rememberDaysSetting)
	if err != nil || !ok || v == "" {
		return s.o.DefaultRememberDays, err
	}
	return int(phpIntCast(v)), nil
}

// RememberDevice is TwoFactorService::generateRememberToken: a new device
// row expiring RememberDays from now, and the token for DeviceCookie.
// Earlier devices stay valid. days is the cookie's lifetime.
func (s *Service) RememberDevice(ctx context.Context, userID int64) (token string, days int, err error) {
	token, err = secret.Alphanumeric(s.o.Rand, deviceTokenLength)
	if err != nil {
		return "", 0, err
	}
	days, readErr := s.RememberDays(ctx)
	if readErr != nil {
		s.o.Logger.WarnContext(ctx, "auth: reading the remember days failed, using the configured default", "error", readErr)
	}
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

// phpIntCast is PHP 8's (int) of a string: is_numeric_string with errors
// allowed reads the leading number, after leading whitespace (" \t\n\r\v\f"),
// with an optional sign, a fraction and an exponent; a string with no
// leading number is 0. An integer too long for int64, or any number with a
// fraction or an exponent, is a float, truncated and saturated at the
// int64 range (zend_dval_to_lval_cap); an infinite one is 0.
func phpIntCast(s string) int64 {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == '\v' || s[i] == '\f') {
		i++
	}
	start := i
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	intStart := i
	for i < len(s) && isASCIIDigit(s[i]) {
		i++
	}
	intDigits := i - intStart
	isFloat := false
	if i < len(s) && s[i] == '.' {
		j := i + 1
		for j < len(s) && isASCIIDigit(s[j]) {
			j++
		}
		if intDigits > 0 || j > i+1 {
			isFloat, i = true, j
		}
	}
	if intDigits == 0 && !isFloat {
		return 0
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && isASCIIDigit(s[j]) {
			for j < len(s) && isASCIIDigit(s[j]) {
				j++
			}
			isFloat, i = true, j
		}
	}
	num := s[start:i]
	if !isFloat {
		if n, err := strconv.ParseInt(num, 10, 64); err == nil {
			return n
		}
	}
	// Past the float range ParseFloat gives an infinity (and an error),
	// which PHP reads as 0, even for a plain digit string.
	f, _ := strconv.ParseFloat(num, 64)
	switch {
	case math.IsInf(f, 0) || math.IsNaN(f):
		return 0
	case f >= math.MaxInt64:
		return math.MaxInt64
	case f <= math.MinInt64:
		return math.MinInt64
	}
	return int64(f)
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }
