package auth_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"

	"golang.org/x/crypto/bcrypt"
)

// Ports of tests/Feature/TwoFactorServiceTest.php, and the two-factor
// checks of architecture 13.6. Helpers here are prefixed "tfa".

// tfaRecoveryHashes opens the user's recovery codes column as stored now.
func tfaRecoveryHashes(t *testing.T, a *testkit.App, userID int64) ([]string, bool) {
	t.Helper()
	u := a.User(t, userID)
	if !u.TwoFactorRecoveryCodes.Valid {
		return nil, false
	}
	plain, err := a.Box.Open(u.TwoFactorRecoveryCodes.V, "users.two_factor_recovery_codes:"+strconv.FormatInt(userID, 10))
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	if err := json.Unmarshal(plain, &hashes); err != nil {
		t.Fatal(err)
	}
	return hashes, true
}

// tfaSetSetting writes an app_settings value.
func tfaSetSetting(t *testing.T, a *testkit.App, key, value string) {
	t.Helper()
	write(t, a, func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, key, store.NewText(value), a.Clock().Now())
	})
}

// tfaMailedCode is the code a 2FA mail carries.
func tfaMailedCode(t *testing.T, html string) string {
	t.Helper()
	m := regexp.MustCompile(`inline-block;">(\d{6})</p>`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("no code in the mail: %s", html)
	}
	return m[1]
}

// tfaDeviceCount counts the user's remembered devices.
func tfaDeviceCount(t *testing.T, a *testkit.App, userID int64) int {
	t.Helper()
	return len(deviceHashes(t, a, userID))
}

func TestTwoFactorService_GenerateCode_GeneratesA6DigitNumericString(t *testing.T) {
	_, svc := setup(t)
	code, err := svc.GenerateCode()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d{6}$`).MatchString(code) {
		t.Errorf("code %q", code)
	}
}

func TestTwoFactorService_GenerateCode_PadsCodesShorterThan6Digits(t *testing.T) {
	_, svc := setup(t)
	for range 50 {
		if code, err := svc.GenerateCode(); err != nil || len(code) != 6 {
			t.Fatalf("code %q, %v", code, err)
		}
	}
	// The smallest value: a random source of zero bytes draws 0, padded.
	zero := auth.New(auth.Options{Now: time.Now, Rand: bytes.NewReader(make([]byte, 64))})
	if code, err := zero.GenerateCode(); err != nil || code != "000000" {
		t.Errorf("code %q, %v; want 000000", code, err)
	}
}

func TestTwoFactorService_EmailCode_IssuesAndVerifiesAnEmailCode(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if len(code) != 6 {
		t.Errorf("code %q", code)
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || !ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

func TestTwoFactorService_EmailCode_InvalidatesTheCodeAfterSuccessfulVerification(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || !ok {
		t.Fatalf("first verify = %v, %v", ok, err)
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || ok {
		t.Errorf("second verify = %v, %v", ok, err)
	}
}

func TestTwoFactorService_EmailCode_RejectsAnIncorrectCode(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, wrong); err != nil || ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
	// A wrong code does not spend the right one.
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || !ok {
		t.Errorf("verify of the right code = %v, %v", ok, err)
	}
}

func TestTwoFactorService_EmailCode_RejectsWhenNoCodeHasBeenIssued(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	if ok, err := svc.VerifyEmailCode(context.Background(), u, "123456"); err != nil || ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

func TestTwoFactorService_EmailCode_RejectsAnExpiredCode(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	a.Clock().Advance(11 * time.Minute)
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

func TestTwoFactorService_Verify_DelegatesToEmailVerificationForEmailMethod(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.Verify(ctx, u, code); err != nil || !ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

func TestTwoFactorService_Verify_ReturnsFalseForUnknownMethod(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	if ok, err := svc.Verify(context.Background(), u, "123456"); err != nil || ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

// An authenticator user without a secret is an error, not a wrong code: PHP
// passes the null secret to AuthenticatorService::verify(string $secret),
// a TypeError (500).
func TestVerify_AuthenticatorWithoutSecretIsAnError(t *testing.T) {
	a, svc := setup(t)
	v := a.CreateUser(t, "v@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorAuthenticator))
	if ok, err := svc.Verify(context.Background(), v, "123456"); err == nil || ok {
		t.Errorf("verify without a secret = %v, %v", ok, err)
	}
}

// The submitted email code counts up to its first NUL byte, as PHP's
// Hash::check of the stored bcrypt hash reads it.
func TestVerifyEmailCode_CutAtNul(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, code[:5]+"\x00"+code[5:]); err != nil || ok {
		t.Errorf("a NUL inside the code passed: %v, %v", ok, err)
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, code+"\x00anything"); err != nil || !ok {
		t.Errorf("the code followed by a NUL = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RecoveryCodes_GeneratesTheConfiguredNumberOfCodes(t *testing.T) {
	_, svc := setup(t)
	codes, err := svc.GenerateRecoveryCodes()
	if err != nil || len(codes) != 8 {
		t.Errorf("%d codes, %v", len(codes), err)
	}
}

func TestTwoFactorService_RecoveryCodes_GeneratesCodesInXXXXXXXXXXFormat(t *testing.T) {
	_, svc := setup(t)
	codes, err := svc.GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^[A-Z0-9]{5}-[A-Z0-9]{5}$`)
	for _, c := range codes {
		if !re.MatchString(c) {
			t.Errorf("code %q", c)
		}
	}
}

func TestTwoFactorService_RecoveryCodes_HashesEachCodeIndividually(t *testing.T) {
	a, svc := setup(t)
	codes, err := svc.GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	hashed, err := svc.HashRecoveryCodes(context.Background(), codes)
	if err != nil {
		t.Fatal(err)
	}
	if len(hashed) != len(codes) {
		t.Fatalf("%d hashes for %d codes", len(hashed), len(codes))
	}
	for i, h := range hashed {
		// Hash::info($hash)['algoName'] is bcrypt: PHP's "$2y$" form.
		if cost, err := bcrypt.Cost([]byte(h)); !strings.HasPrefix(h, "$2y$") || len(h) != 60 || err != nil || cost != a.BcryptCost() {
			t.Errorf("hash %q (cost %d)", h, cost)
		}
		if !(auth.Bcrypt{}).Compare(h, []byte(codes[i])) {
			t.Errorf("hash %d does not match its code", i)
		}
	}
}

func TestTwoFactorService_RecoveryCodes_VerifiesAValidRecoveryCodeAndConsumesIt(t *testing.T) {
	a, svc := setup(t)
	codes, err := svc.GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes(codes...))
	before := a.User(t, u.ID).UpdatedAt
	a.Clock().Advance(time.Second)
	if ok, err := svc.SpendRecoveryCode(context.Background(), u, codes[0]); err != nil || !ok {
		t.Fatalf("spend = %v, %v", ok, err)
	}
	hashes, _ := tfaRecoveryHashes(t, a, u.ID)
	if len(hashes) != len(codes)-1 {
		t.Errorf("%d codes left, want %d", len(hashes), len(codes)-1)
	}
	if after := a.User(t, u.ID).UpdatedAt; after == before {
		t.Error("updated_at not written ($user->update)")
	}
}

func TestTwoFactorService_RecoveryCodes_VerifiesRecoveryCodesCaseInsensitively(t *testing.T) {
	a, svc := setup(t)
	codes, err := svc.GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes(codes...))
	if ok, err := svc.SpendRecoveryCode(context.Background(), u, strings.ToLower(codes[0])); err != nil || !ok {
		t.Errorf("spend = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RecoveryCodes_RejectsAnInvalidRecoveryCode(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	if ok, err := svc.SpendRecoveryCode(context.Background(), u, "XXXXX-YYYYY"); err != nil || ok {
		t.Errorf("spend = %v, %v", ok, err)
	}
	if hashes, _ := tfaRecoveryHashes(t, a, u.ID); len(hashes) != 8 {
		t.Errorf("%d codes left, want 8", len(hashes))
	}
	// A user without recovery codes has none to spend.
	v := a.CreateUser(t, "v@example.test", store.RoleMember)
	if ok, err := svc.SpendRecoveryCode(context.Background(), v, "XXXXX-YYYYY"); err != nil || ok {
		t.Errorf("spend without codes = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RememberToken_GeneratesAndVerifiesARememberToken(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	token, days, err := svc.RememberDevice(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 64 || days != 30 {
		t.Errorf("token %q, %d days", token, days)
	}
	if ok, err := svc.CheckRememberedDevice(ctx, u.ID, token); err != nil || !ok {
		t.Errorf("check = %v, %v", ok, err)
	}
	if got := deviceHashes(t, a, u.ID); len(got) != 1 || got[0] != auth.DeviceHash(token) {
		t.Errorf("stored hashes %v", got)
	}
	// hash('sha256', 'abc'): lowercase hex.
	if got := auth.DeviceHash("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Errorf("DeviceHash(abc) = %s", got)
	}
}

func TestTwoFactorService_RememberToken_KeepsPreviouslyIssuedTokensValidWhenANewOneIsGenerated(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	tokenA, _, err := svc.RememberDevice(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	tokenB, _, err := svc.RememberDevice(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tok := range []string{tokenA, tokenB} {
		if ok, err := svc.CheckRememberedDevice(ctx, u.ID, tok); err != nil || !ok {
			t.Errorf("check = %v, %v", ok, err)
		}
	}
}

func TestTwoFactorService_RememberToken_UpdatesLastUsedAtOnASuccessfulVerification(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	token, _, err := svc.RememberDevice(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	read := func() (lastUsed store.Text, updated string) {
		t.Helper()
		if err := a.Store.Read().QueryRowContext(ctx,
			`SELECT last_used_at, updated_at FROM two_factor_remembered_devices WHERE user_id = ?`, u.ID).Scan(&lastUsed, &updated); err != nil {
			t.Fatal(err)
		}
		return lastUsed, updated
	}
	if lastUsed, _ := read(); lastUsed.Valid {
		t.Fatalf("last_used_at %q before any check", lastUsed.V)
	}
	a.Clock().Advance(time.Minute)
	if ok, err := svc.CheckRememberedDevice(ctx, u.ID, token); err != nil || !ok {
		t.Fatalf("check = %v, %v", ok, err)
	}
	want := store.FormatTime(a.Clock().Now())
	if lastUsed, updated := read(); !lastUsed.Valid || lastUsed.V != want || updated != want {
		t.Errorf("last_used_at %v, updated_at %q; want both %q", lastUsed, updated, want)
	}
}

func TestTwoFactorService_RememberToken_RejectsAnExpiredToken(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	token, days, err := svc.RememberDevice(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.Clock().Advance(time.Duration(days+1) * 24 * time.Hour)
	if ok, err := svc.CheckRememberedDevice(ctx, u.ID, token); err != nil || ok {
		t.Errorf("check = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RememberToken_RejectsAnInvalidToken(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	if _, _, err := svc.RememberDevice(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.CheckRememberedDevice(ctx, u.ID, "wrong-token"); err != nil || ok {
		t.Errorf("check = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RememberToken_RejectsNullToken(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	// No cookie is "", and PHP's falsy "0" is no cookie either.
	for _, tok := range []string{"", "0"} {
		if ok, err := svc.CheckRememberedDevice(context.Background(), u.ID, tok); err != nil || ok {
			t.Errorf("check %q = %v, %v", tok, ok, err)
		}
	}
}

func TestTwoFactorService_RememberToken_RejectsWhenUserHasNoStoredToken(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	if ok, err := svc.CheckRememberedDevice(context.Background(), u.ID, "some-token"); err != nil || ok {
		t.Errorf("check = %v, %v", ok, err)
	}
	// Nor does another user's device count.
	other := a.CreateUser(t, "o@example.test", store.RoleMember)
	token, _, err := svc.RememberDevice(context.Background(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.CheckRememberedDevice(context.Background(), u.ID, token); err != nil || ok {
		t.Errorf("another user's device = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RememberToken_PrunesExpiredRememberedDevices(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	_, days, err := svc.RememberDevice(ctx, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.Clock().Advance(time.Duration(days+1) * 24 * time.Hour)
	if _, _, err := svc.RememberDevice(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if n := tfaDeviceCount(t, a, u.ID); n != 2 {
		t.Fatalf("%d devices, want 2", n)
	}
	pruned, err := svc.PruneExpiredDevices(ctx)
	if err != nil || pruned != 1 {
		t.Errorf("pruned %d, %v; want 1", pruned, err)
	}
	if n := tfaDeviceCount(t, a, u.ID); n != 1 {
		t.Errorf("%d devices, want 1", n)
	}
}

func TestTwoFactorService_EnableAndDisable_EnablesTwoFactorAndReturnsRecoveryCodes(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	codes, err := svc.EnableTwoFactor(context.Background(), u.ID, store.TwoFactorEmail, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	row := a.User(t, u.ID)
	if len(codes) != 8 || row.TwoFactorMethod.V != "email" || !row.TwoFactorConfirmedAt.Valid || row.TwoFactorSecret.Valid {
		t.Errorf("%d codes, row %+v", len(codes), row)
	}
	hashes, _ := tfaRecoveryHashes(t, a, u.ID)
	if len(hashes) != len(codes) {
		t.Errorf("%d stored codes, want %d", len(hashes), len(codes))
	}
	if !auth.TwoFactorEnabled(row) {
		t.Error("two-factor not enabled")
	}
	// Each returned code spends once.
	if ok, err := svc.SpendRecoveryCode(context.Background(), row, codes[3]); err != nil || !ok {
		t.Errorf("spend = %v, %v", ok, err)
	}

	// The authenticator method seals its secret, and Verify opens it.
	secretValue := "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP"
	a.Sensitive(secretValue)
	v := a.CreateUser(t, "v@example.test", store.RoleMember)
	if _, err := svc.EnableTwoFactor(context.Background(), v.ID, store.TwoFactorAuthenticator, secretValue, nil); err != nil {
		t.Fatal(err)
	}
	vrow := a.User(t, v.ID)
	if !vrow.TwoFactorSecret.Valid || strings.Contains(vrow.TwoFactorSecret.V, secretValue) {
		t.Fatalf("two_factor_secret %+v", vrow.TwoFactorSecret)
	}
	code, err := auth.TOTPCode(secretValue, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.Verify(context.Background(), vrow, code); err != nil || !ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
	if _, err := svc.EnableTwoFactor(context.Background(), v.ID, "sms", "", nil); err == nil {
		t.Error("an unknown method was accepted")
	}
}

func TestTwoFactorService_EnableAndDisable_DisablesTwoFactorAndClearsAllColumnsAndRememberedDevices(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorAuthenticator), testkit.TOTPSecret("JBSWY3DPEHPK3PXP"))
	ctx := context.Background()
	if _, _, err := svc.RememberDevice(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.DisableTwoFactor(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	row := a.User(t, u.ID)
	if row.TwoFactorMethod.Valid || row.TwoFactorSecret.Valid || row.TwoFactorRecoveryCodes.Valid || row.TwoFactorConfirmedAt.Valid {
		t.Errorf("columns left: %+v", row)
	}
	if n := tfaDeviceCount(t, a, u.ID); n != 0 {
		t.Errorf("%d devices left", n)
	}
}

// tfaLimited is TwoFactorService::isRateLimited: the challenge key holds
// the maximum, read without counting.
func tfaLimited(t *testing.T, a *testkit.App, userID int64) bool {
	t.Helper()
	limited, _, err := store.TooManyAttempts(context.Background(), a.Store.Read(), "two_factor_challenge:"+strconv.FormatInt(userID, 10), 5, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	return limited
}

func TestTwoFactorService_RateLimiting_IsNotRateLimitedInitially(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	if tfaLimited(t, a, u.ID) {
		t.Error("limited before any attempt")
	}
	if ok, err := svc.ReserveChallenge(context.Background(), u.ID); err != nil || !ok {
		t.Errorf("the first attempt = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RateLimiting_BecomesRateLimitedAfterMaxAttempts(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	for i := range 5 {
		if ok, err := svc.ReserveChallenge(ctx, u.ID); err != nil || !ok {
			t.Fatalf("attempt %d = %v, %v", i+1, ok, err)
		}
	}
	if !tfaLimited(t, a, u.ID) {
		t.Error("not limited after 5 attempts")
	}
	if ok, err := svc.ReserveChallenge(ctx, u.ID); err != nil || ok {
		t.Errorf("the sixth attempt = %v, %v", ok, err)
	}
	// The window is ten minutes.
	a.Clock().Advance(10*time.Minute + time.Second)
	if ok, err := svc.ReserveChallenge(ctx, u.ID); err != nil || !ok {
		t.Errorf("an attempt after the window = %v, %v", ok, err)
	}
}

func TestTwoFactorService_RateLimiting_ClearsTheRateLimit(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	ctx := context.Background()
	for range 5 {
		if _, err := svc.ReserveChallenge(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.ClearChallenge(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if tfaLimited(t, a, u.ID) {
		t.Error("still limited after the clear")
	}
	if ok, err := svc.ReserveChallenge(ctx, u.ID); err != nil || !ok {
		t.Errorf("an attempt after the clear = %v, %v", ok, err)
	}
}

// TestImport_TwoFactorColumnsWorkThroughAuth: the columns as the importer
// writes them (PHP's decrypted plaintext resealed k1: with AAD
// users.<column>:<id>) work: the recovery list is PHP's json_encode, with
// escaped slashes, and the secret is the bare base32 string.
func TestImport_TwoFactorColumnsWorkThroughAuth(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorAuthenticator))
	const totpSecret = "JBSWY3DPEHPK3PXP"
	codes := []string{"ABCDE-12345", "FGHIJ-67890"}
	a.Sensitive(totpSecret)
	a.Sensitive(codes...)
	var parts []string
	for _, c := range codes {
		h, err := (auth.Bcrypt{}).Hash([]byte(c), 4)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, `"`+strings.ReplaceAll(h, "/", `\/`)+`"`)
	}
	phpJSON := "[" + strings.Join(parts, ",") + "]"
	id := strconv.FormatInt(u.ID, 10)
	sealedCodes, err := a.Box.Seal([]byte(phpJSON), "users.two_factor_recovery_codes:"+id)
	if err != nil {
		t.Fatal(err)
	}
	sealedSecret, err := a.Box.Seal([]byte(totpSecret), "users.two_factor_secret:"+id)
	if err != nil {
		t.Fatal(err)
	}
	write(t, a, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `UPDATE users SET two_factor_secret = ?, two_factor_recovery_codes = ? WHERE id = ?`,
			sealedSecret, sealedCodes, u.ID)
		return err
	})
	row := a.User(t, u.ID)
	ctx := context.Background()

	if ok, err := svc.SpendRecoveryCode(ctx, row, "fghij-67890"); err != nil || !ok {
		t.Errorf("spending an imported recovery code = %v, %v", ok, err)
	}
	if hashes, _ := tfaRecoveryHashes(t, a, u.ID); len(hashes) != 1 || !(auth.Bcrypt{}).Compare(hashes[0], []byte(codes[0])) {
		t.Errorf("left %v", hashes)
	}
	code, err := auth.TOTPCode(totpSecret, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.Verify(ctx, row, code); err != nil || !ok {
		t.Errorf("verifying with the imported secret = %v, %v", ok, err)
	}

	// A value sealed for another user (AAD mismatch) does not open.
	other := a.CreateUser(t, "o@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorAuthenticator))
	write(t, a, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `UPDATE users SET two_factor_secret = ? WHERE id = ?`, sealedSecret, other.ID)
		return err
	})
	if _, err := svc.Verify(ctx, a.User(t, other.ID), code); err == nil {
		t.Error("another user's sealed secret opened")
	}
}

// TestRecovery_ParallelSpendOnce: two requests spending the same code at
// once; exactly one succeeds (D19).
func TestRecovery_ParallelSpendOnce(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail),
		testkit.RecoveryCodes("ABCDE-12345", "FGHIJ-67890"))
	const n = 4
	var wg sync.WaitGroup
	results := make([]bool, n)
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { results[i], errs[i] = svc.SpendRecoveryCode(context.Background(), u, "abcde-12345") })
	}
	wg.Wait()
	won := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if results[i] {
			won++
		}
	}
	if won != 1 {
		t.Errorf("%d spends succeeded, want 1", won)
	}
	if hashes, _ := tfaRecoveryHashes(t, a, u.ID); len(hashes) != 1 {
		t.Errorf("%d codes left, want 1", len(hashes))
	}
}

// TestEmailCode_ParallelVerifyOnce: one emailed code verified by parallel
// requests passes once.
func TestEmailCode_ParallelVerifyOnce(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	code, err := svc.IssueEmailCode(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	results := make([]bool, n)
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() { results[i], errs[i] = svc.VerifyEmailCode(context.Background(), u, code) })
	}
	wg.Wait()
	won := 0
	for i := range n {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if results[i] {
			won++
		}
	}
	if won != 1 {
		t.Errorf("%d verifications passed, want 1", won)
	}
}

// TestEmailCode_ConstantTimeCompare: the kv holds the HMAC of the user id
// and the code under the email-code subkey, never the code, and a code is
// bound to its user. The compare itself goes through secret.MACEqual
// (twofactor.go has no other comparison of the stored value).
func TestEmailCode_ConstantTimeCompare(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	other := a.CreateUser(t, "o@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	ctx := context.Background()
	code, err := svc.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := kv(t, a, "two_factor_code:"+strconv.FormatInt(u.ID, 10))
	if !ok {
		t.Fatal("no code stored")
	}
	key, err := secret.ParseKey(secret.New(testkit.Secret))
	if err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(secret.MAC(key.Subkey(secret.LabelEmailCode), strconv.FormatInt(u.ID, 10), code))
	if stored != want || strings.Contains(stored, code) {
		t.Errorf("stored %q, want the MAC %q", stored, want)
	}
	// The kv entry expires with the code.
	a.Clock().Advance(10 * time.Minute)
	if _, ok := kv(t, a, "two_factor_code:"+strconv.FormatInt(u.ID, 10)); ok {
		t.Error("the code outlived its ten minutes")
	}
	a.Clock().Advance(-10 * time.Minute)
	// User A's code is not user B's.
	if ok, err := svc.VerifyEmailCode(ctx, other, code); err != nil || ok {
		t.Errorf("another user's code = %v, %v", ok, err)
	}
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || !ok {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

// TestRememberDays_PHPIntCast: the admin setting is read as PHP's (int)
// cast; unset or "" falls back to KLOG_TWO_FACTOR_REMEMBER_DAYS.
func TestRememberDays_PHPIntCast(t *testing.T) {
	a, svc := setup(t, testkit.WithEnv("KLOG_TWO_FACTOR_REMEMBER_DAYS=12"))
	ctx := context.Background()
	if days := svc.RememberDays(ctx); days != 12 {
		t.Errorf("unset: %d", days)
	}
	for in, want := range map[string]int{"": 12, "3": 3, " 7 days": 7, "1e2": 100, "abc": 0, "-4": -4, "2.9": 2} {
		tfaSetSetting(t, a, "two_factor_remember_days", in)
		if days := svc.RememberDays(ctx); days != want {
			t.Errorf("%q: %d; want %d", in, days, want)
		}
	}
	// The device row and the cookie lifetime follow it.
	tfaSetSetting(t, a, "two_factor_remember_days", "3")
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	token, days, err := svc.RememberDevice(ctx, u.ID)
	if err != nil || days != 3 {
		t.Fatalf("%d days, %v", days, err)
	}
	var expires string
	if err := a.Store.Read().QueryRowContext(ctx, `SELECT expires_at FROM two_factor_remembered_devices WHERE token_hash = ?`,
		auth.DeviceHash(token)).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if want := store.FormatTime(a.Clock().Now().AddDate(0, 0, 3)); expires != want {
		t.Errorf("expires_at %q, want %q", expires, want)
	}
}

// TestSendEmailCode_MailsTheIssuedCode: the mail goes to the user's name
// and address, after the code is stored; a send failure keeps the code.
func TestSendEmailCode_MailsTheIssuedCode(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.Name("Ana"), testkit.TwoFactor(store.TwoFactorEmail))
	ctx := context.Background()
	if err := svc.SendEmailCode(ctx, u); err != nil {
		t.Fatal(err)
	}
	m, ok := a.Mail().Last()
	if !ok || m.To.Email != "u@example.test" || m.To.Name != "Ana" || m.Subject != "Klog \u2014 Your verification code" {
		t.Fatalf("mail %+v", m)
	}
	code := tfaMailedCode(t, m.HTML)
	if ok, err := svc.VerifyEmailCode(ctx, u, code); err != nil || !ok {
		t.Errorf("the mailed code %q = %v, %v", code, ok, err)
	}

	a.Mail().FailNext(io.ErrUnexpectedEOF)
	if err := svc.SendEmailCode(ctx, u); !errors.Is(err, auth.ErrCodeNotSent) {
		t.Fatalf("a failed send: %v, want ErrCodeNotSent", err)
	}
	if _, ok := kv(t, a, "two_factor_code:"+strconv.FormatInt(u.ID, 10)); !ok {
		t.Error("the code issued before the failed send is gone")
	}
}

// TestDisableTwoFactor_UpdatedAtOnlyWhenSomethingChanges: $user->update
// saves nothing when no column changes, so disabling a user without
// two-factor leaves updated_at alone (its devices still go), while a user
// with two-factor gets updated_at written.
func TestDisableTwoFactor_UpdatedAtOnlyWhenSomethingChanges(t *testing.T) {
	a, svc := setup(t)
	ctx := context.Background()
	plain := a.CreateUser(t, "u@example.test", store.RoleMember)
	if _, _, err := svc.RememberDevice(ctx, plain.ID); err != nil {
		t.Fatal(err)
	}
	enabled := a.CreateUser(t, "v@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	plainBefore, enabledBefore := a.User(t, plain.ID).UpdatedAt, a.User(t, enabled.ID).UpdatedAt
	a.Clock().Advance(time.Minute)
	for _, id := range []int64{plain.ID, enabled.ID} {
		if err := svc.DisableTwoFactor(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got := a.User(t, plain.ID).UpdatedAt; got != plainBefore {
		t.Errorf("updated_at of a user without two-factor went from %v to %v", plainBefore, got)
	}
	if n := tfaDeviceCount(t, a, plain.ID); n != 0 {
		t.Errorf("%d devices left", n)
	}
	if got := a.User(t, enabled.ID).UpdatedAt; got == enabledBefore {
		t.Error("updated_at of a user with two-factor not written")
	}
}

// The sealed recovery-codes plaintext is the JSON PHP's array cast writes:
// json_encode escapes "/" (bcrypt hashes hold it), and Go reads either.
func TestRecovery_SealedAsJSONEncodeWritesIt(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	codes, err := svc.EnableTwoFactor(context.Background(), u.ID, store.TwoFactorEmail, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	row := a.User(t, u.ID)
	plain, err := a.Box.Open(row.TwoFactorRecoveryCodes.V, "users.two_factor_recovery_codes:"+strconv.FormatInt(u.ID, 10))
	if err != nil {
		t.Fatal(err)
	}
	var hashes []string
	if err := json.Unmarshal(plain, &hashes); err != nil {
		t.Fatal(err)
	}
	escaped := 0
	for _, h := range hashes {
		escaped += strings.Count(h, "/")
	}
	if strings.Count(string(plain), `\/`) != escaped || strings.Count(string(plain), "/") != escaped {
		t.Errorf("not escaped as json_encode does: %s", plain)
	}
	if ok, err := svc.SpendRecoveryCode(context.Background(), a.User(t, u.ID), codes[0]); err != nil || !ok {
		t.Errorf("a code from the escaped list = %v, %v", ok, err)
	}
}
