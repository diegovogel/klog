package auth

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// Two-factor authentication (TwoFactorService, TwoFactorChallengeController,
// architecture 5.4): emailed codes, the authenticator's TOTP, the challenge
// limiter, and turning it on and off. Recovery codes are in recovery.go,
// remembered devices in devices.go.

// TwoFactorEnabled is User::hasTwoFactorEnabled: a method and a
// confirmation.
func TwoFactorEnabled(u store.User) bool {
	return u.TwoFactorMethod.Valid && u.TwoFactorConfirmedAt.Valid
}

// UsesTwoFactorMethod is User::usesTwoFactorMethod.
func UsesTwoFactorMethod(u store.User, m store.TwoFactorMethod) bool {
	return u.TwoFactorMethod.Valid && u.TwoFactorMethod.V == string(m)
}

// GenerateCode is a 6-digit code, zero padded (str_pad(random_int(0,
// 999999), 6, '0', STR_PAD_LEFT) has the same distribution).
func (s *Service) GenerateCode() (string, error) {
	return secret.Digits(s.o.Rand, 6)
}

// emailCodeKey is the kv key of a user's emailed code.
func emailCodeKey(userID int64) string {
	return "two_factor_code:" + strconv.FormatInt(userID, 10)
}

// emailCodeMAC is what the kv holds for a code: the HMAC of the user id and
// the code under the email-code subkey, never the code itself (PHP stores a
// bcrypt hash; a MAC compared in constant time does the same job without a
// bcrypt per attempt).
func (s *Service) emailCodeMAC(userID int64, code string) []byte {
	return secret.MAC(s.o.EmailCodeKey, strconv.FormatInt(userID, 10), code)
}

// IssueEmailCode is TwoFactorService::issueEmailCode: a new code replaces
// the user's previous one and lives CodeTTL.
func (s *Service) IssueEmailCode(ctx context.Context, u store.User) (string, error) {
	code, err := s.GenerateCode()
	if err != nil {
		return "", err
	}
	stored := hex.EncodeToString(s.emailCodeMAC(u.ID, code))
	expires := s.o.Now().Add(s.o.CodeTTL)
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return store.PutKV(tx.Context(), tx, emailCodeKey(u.ID), stored, expires)
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

// SendEmailCode is TwoFactorChallengeController::sendEmailCode: issue a code,
// then mail it to the user's name and address, after the Write that stored
// it. A send error is returned (a 500, as PHP's); the code stays issued.
func (s *Service) SendEmailCode(ctx context.Context, u store.User) error {
	code, err := s.IssueEmailCode(ctx, u)
	if err != nil {
		return err
	}
	msg, err := mail.TwoFactorCode(s.o.Site, mail.Address{Name: u.Name, Email: u.Email}, code, int(s.o.CodeTTL/time.Minute))
	if err != nil {
		return err
	}
	if err := s.o.Mail.Send(ctx, msg); err != nil {
		return fmt.Errorf("auth: sending the two-factor code to user %d: %w", u.ID, err)
	}
	return nil
}

// VerifyEmailCode is TwoFactorService::verifyEmailCode: the live code
// matches, and is then spent. The read, the constant-time compare and the
// delete run in one Write, so a code passes once even under parallel
// requests (PHP's get then forget can pass twice; sequentially the two
// agree). PHP stores a bcrypt hash of the code, and Hash::check reads the
// submitted code as password_verify does, up to its first NUL byte, so the
// code is cut there before the MAC (a 6-digit code never reaches bcrypt's
// 72-byte cut).
func (s *Service) VerifyEmailCode(ctx context.Context, u store.User, code string) (bool, error) {
	if i := strings.IndexByte(code, 0); i >= 0 {
		code = code[:i]
	}
	want := s.emailCodeMAC(u.ID, code)
	var ok bool
	err := s.o.DB.Write(ctx, func(tx *store.Tx) error {
		ok = false
		v, live, err := store.GetKV(tx.Context(), tx, emailCodeKey(u.ID), s.o.Now())
		if err != nil || !live {
			return err
		}
		stored, err := hex.DecodeString(v)
		if err != nil || !secret.MACEqual(stored, want) {
			return nil
		}
		ok = true
		return store.DeleteKV(tx.Context(), tx, emailCodeKey(u.ID))
	})
	if err != nil {
		return false, err
	}
	return ok, nil
}

// Verify is TwoFactorService::verify: the code by the user's method, an
// emailed code or the authenticator's TOTP (always available in Go,
// planned difference 1). No method is false. An authenticator user without
// a secret is an error, as PHP's AuthenticatorService::verify(string
// $secret) throws a TypeError on null (a 500).
func (s *Service) Verify(ctx context.Context, u store.User, code string) (bool, error) {
	switch {
	case UsesTwoFactorMethod(u, store.TwoFactorEmail):
		return s.VerifyEmailCode(ctx, u, code)
	case UsesTwoFactorMethod(u, store.TwoFactorAuthenticator):
		if !u.TwoFactorSecret.Valid {
			return false, fmt.Errorf("auth: user %d uses the authenticator but has no TOTP secret", u.ID)
		}
		plain, err := s.o.Box.Open(u.TwoFactorSecret.V, columnContext("two_factor_secret", u.ID))
		if err != nil {
			return false, fmt.Errorf("auth: opening the TOTP secret of user %d: %w", u.ID, err)
		}
		return TOTPVerify(string(plain), code, s.o.Now()), nil
	}
	return false, nil
}

// columnContext is the AAD of a sealed users column: users.<column>:<id>.
func columnContext(column string, userID int64) string {
	return "users." + column + ":" + strconv.FormatInt(userID, 10)
}

// challengeKey is the limiter key of the challenge (TwoFactorService's
// rateLimitKey).
func challengeKey(userID int64) string {
	return "two_factor_challenge:" + strconv.FormatInt(userID, 10)
}

// ReserveChallenge counts one challenge attempt before any code is checked
// (D18): ChallengeMax attempts per ChallengeDecay window, in its own short
// Write. allowed is false once the window is full, and that attempt is not
// counted. PHP checks isRateLimited, then hits only on a failure, and a
// success clears the key, so the counts agree sequentially; reserving first
// also bounds parallel attempts, which matters most for recovery codes (up
// to 8 bcrypt compares each).
func (s *Service) ReserveChallenge(ctx context.Context, userID int64) (allowed bool, err error) {
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		d, err := store.Attempt(tx.Context(), tx, challengeKey(userID), s.o.ChallengeMax, s.o.ChallengeDecay, s.o.Now())
		allowed = d.Allowed
		return err
	})
	return allowed, err
}

// ClearChallenge is TwoFactorService::clearRateLimit, inside the caller's
// Write.
func (s *Service) ClearChallenge(ctx context.Context, tx *store.Tx, userID int64) error {
	return store.ClearAttempts(ctx, tx, challengeKey(userID))
}

// EnableTwoFactor is TwoFactorService::enable: new recovery codes (hashed
// before the Write), the method and two_factor_confirmed_at. totpSecret is
// the authenticator's base32 secret, sealed into two_factor_secret; ""
// leaves that column as it is, as enable() does. It returns the plain codes,
// shown once.
func (s *Service) EnableTwoFactor(ctx context.Context, userID int64, m store.TwoFactorMethod, totpSecret string) ([]string, error) {
	if _, err := store.ParseTwoFactorMethod(string(m)); err != nil {
		return nil, err
	}
	codes, err := s.GenerateRecoveryCodes()
	if err != nil {
		return nil, err
	}
	hashes, err := s.HashRecoveryCodes(codes)
	if err != nil {
		return nil, err
	}
	sealedCodes, err := s.sealRecoveryCodes(userID, hashes)
	if err != nil {
		return nil, err
	}
	var sealedSecret store.Text
	if totpSecret != "" {
		v, err := s.o.Box.Seal([]byte(totpSecret), columnContext("two_factor_secret", userID))
		if err != nil {
			return nil, err
		}
		sealedSecret = store.NewText(v)
	}
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		return store.EnableTwoFactor(tx.Context(), tx, userID, m, sealedSecret, store.NewText(sealedCodes), s.o.Now())
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// DisableTwoFactor is TwoFactorService::disable: the four two-factor
// columns cleared and every remembered device forgotten, in one Write.
// $user->update saves nothing when no column changes, so a user whose four
// columns are already NULL keeps its updated_at; the devices go either way.
func (s *Service) DisableTwoFactor(ctx context.Context, userID int64) error {
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		u, ok, err := store.UserByID(tx.Context(), tx, userID)
		if err != nil {
			return err
		}
		if ok && (u.TwoFactorMethod.Valid || u.TwoFactorSecret.Valid || u.TwoFactorRecoveryCodes.Valid || u.TwoFactorConfirmedAt.Valid) {
			if err := store.DisableTwoFactor(tx.Context(), tx, userID, s.o.Now()); err != nil {
				return err
			}
		}
		return store.DeleteUserDevices(tx.Context(), tx, userID, "")
	})
}
