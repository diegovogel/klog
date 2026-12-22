package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// Recovery codes (TwoFactorService, architecture 4.4 and D19): each a
// bcrypt hash, the list JSON in users.two_factor_recovery_codes, sealed
// k1: with AAD users.two_factor_recovery_codes:<id>.

// GenerateRecoveryCodes is TwoFactorService::generateRecoveryCodes:
// RecoveryCount codes, strtoupper(Str::random(5).'-'.Str::random(5)).
func (s *Service) GenerateRecoveryCodes() ([]string, error) {
	codes := make([]string, s.o.RecoveryCount)
	for i := range codes {
		raw, err := secret.Alphanumeric(s.o.Rand, 10)
		if err != nil {
			return nil, err
		}
		codes[i] = strings.ToUpper(raw[:5] + "-" + raw[5:])
	}
	return codes, nil
}

// HashRecoveryCodes is TwoFactorService::hashRecoveryCodes: Hash::make of
// each code, at KLOG_BCRYPT_COST. Never call it inside a Write.
func (s *Service) HashRecoveryCodes(ctx context.Context, codes []string) ([]string, error) {
	out := make([]string, len(codes))
	for i, c := range codes {
		h, err := s.HashPassword(ctx, c)
		if err != nil {
			return nil, err
		}
		out[i] = h
	}
	return out, nil
}

// openRecoveryCodes reads a user's sealed list of hashes; NULL is none.
func (s *Service) openRecoveryCodes(u store.User) ([]string, error) {
	if !u.TwoFactorRecoveryCodes.Valid {
		return nil, nil
	}
	plain, err := s.o.Box.Open(u.TwoFactorRecoveryCodes.V, columnContext("two_factor_recovery_codes", u.ID))
	if err != nil {
		return nil, fmt.Errorf("auth: opening the recovery codes of user %d: %w", u.ID, err)
	}
	var hashes []string
	if err := json.Unmarshal(plain, &hashes); err != nil {
		return nil, fmt.Errorf("auth: the recovery codes of user %d are not a JSON list of strings: %w", u.ID, err)
	}
	return hashes, nil
}

// sealRecoveryCodes seals a list of hashes for the user's column, as the
// JSON PHP's array cast writes: an empty list is [], and "/" is escaped as
// json_encode escapes it, so the plaintext is the same whichever app wrote
// it (the importer carries PHP's over unchanged).
func (s *Service) sealRecoveryCodes(userID int64, hashes []string) (string, error) {
	if hashes == nil {
		hashes = []string{}
	}
	plain, err := json.Marshal(hashes)
	if err != nil {
		return "", err
	}
	// A "/" can only be inside a string here, and a bcrypt hash has no
	// character json.Marshal escapes differently from json_encode.
	plain = bytes.ReplaceAll(plain, []byte("/"), []byte(`\/`))
	return s.o.Box.Seal(plain, columnContext("two_factor_recovery_codes", userID))
}

// RegenerateRecoveryCodes replaces the user's codes (the settings form, with
// two-factor on or off) and returns the new ones, shown once. inWrite, unless
// nil, runs in the same Write (the session's new id).
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, userID int64, inWrite func(*store.Tx) error) ([]string, error) {
	codes, err := s.GenerateRecoveryCodes()
	if err != nil {
		return nil, err
	}
	hashes, err := s.HashRecoveryCodes(ctx, codes)
	if err != nil {
		return nil, err
	}
	sealed, err := s.sealRecoveryCodes(userID, hashes)
	if err != nil {
		return nil, err
	}
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		if err := store.SetRecoveryCodes(tx.Context(), tx, userID, sealed, s.o.Now()); err != nil {
			return err
		}
		if inWrite == nil {
			return nil
		}
		return inWrite(tx)
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// RecoveryCodesLeft is User::unusedRecoveryCodeCount. A column that does not
// open is an error, as PHP's DecryptException.
func (s *Service) RecoveryCodesLeft(u store.User) (int, error) {
	hashes, err := s.openRecoveryCodes(u)
	return len(hashes), err
}

// RecoveryCodeTotal is how many codes a user gets.
func (s *Service) RecoveryCodeTotal() int { return s.o.RecoveryCount }

// SpendRecoveryCode is TwoFactorService::verifyRecoveryCode: the code, upper
// cased as strtoupper does (ASCII only), is compared with each stored hash
// in order until one matches; up to RecoveryCount bcrypt compares, under the
// bcrypt slots and outside any Write. Then one Write re-reads the user,
// removes that exact hash and reseals the rest (updated_at written, as
// $user->update). A hash that is already gone (a parallel request spent it)
// fails as an invalid code, so a code is spent once (D19).
func (s *Service) SpendRecoveryCode(ctx context.Context, u store.User, code string) (bool, error) {
	hashes, err := s.openRecoveryCodes(u)
	if err != nil {
		return false, err
	}
	upper := asciiUpper(code)
	matched := ""
	for _, h := range hashes {
		// A request that ended stops comparing (each compare is ~bcrypt).
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if s.checkHash(ctx, h, upper) {
			matched = h
			break
		}
	}
	if matched == "" {
		return false, nil
	}
	var spent bool
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		spent = false
		row, ok, err := store.UserByID(tx.Context(), tx, u.ID)
		if err != nil || !ok {
			return err
		}
		current, err := s.openRecoveryCodes(row)
		if err != nil {
			return err
		}
		i := slices.Index(current, matched)
		if i < 0 {
			return nil
		}
		sealed, err := s.sealRecoveryCodes(u.ID, slices.Delete(current, i, i+1))
		if err != nil {
			return err
		}
		spent = true
		return store.SetRecoveryCodes(tx.Context(), tx, u.ID, sealed, s.o.Now())
	})
	if err != nil {
		return false, err
	}
	return spent, nil
}

// asciiUpper is PHP's strtoupper: only a to z change (PHP 8 is
// locale-insensitive).
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}
