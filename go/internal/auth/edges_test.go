package auth_test

// The edges: what each operation does when randomness, a stored value or the
// request itself fails it, and the exact forms of what it stores.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
	"github.com/diegovogel/klog/internal/testkit"
)

// flakyRand is a random source that works left more times and then fails.
type flakyRand struct {
	left   int
	failed bool
}

var errNoRandom = errors.New("no randomness")

func (f *flakyRand) Read(p []byte) (int, error) {
	if f.left == 0 {
		f.failed = true
		return 0, errNoRandom
	}
	f.left--
	return rand.Read(p)
}

func testKey(t *testing.T) secret.Key {
	t.Helper()
	key, err := secret.ParseKey(secret.New(testkit.Secret))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// serviceOn is a second auth service over a, under the app's secret, with a
// random source of the test's own.
func serviceOn(t *testing.T, a *testkit.App, r io.Reader) *auth.Service {
	t.Helper()
	key := testKey(t)
	box, err := secret.NewBox(r, key)
	if err != nil {
		t.Fatal(err)
	}
	return auth.New(auth.Options{
		DB: a.Store, Sessions: a.Sessions(), Now: a.Clock().Now, Rand: r, Cost: testkit.DefaultBcryptCost, Box: box,
		RememberKeys: [][]byte{key.Subkey(secret.LabelRemember)}, EmailCodeKey: key.Subkey(secret.LabelEmailCode),
		Mail: a.Mail(), Site: mail.Site{AppName: "Klog", URL: &url.URL{Scheme: "http", Host: "localhost"}}, DefaultRememberDays: 30,
	})
}

func mustExec(t *testing.T, a *testkit.App, query string, args ...any) {
	t.Helper()
	write(t, a, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query, args...)
		return err
	})
}

// Every read of the random source, failed in turn: the operation reports it,
// hands out nothing and writes nothing.
func TestRandom_AFailedReadIsNeverASecret(t *testing.T) {
	ctx := context.Background()
	gave := func(value bool, err error) error {
		if err != nil && value {
			t.Errorf("a value beside the error %v", err)
		}
		return err
	}
	type op func(a *testkit.App, s *auth.Service, u store.User) error
	cases := map[string]op{
		"invite": func(_ *testkit.App, s *auth.Service, _ store.User) error {
			inv, err := s.Invite(ctx, auth.NewInvite{Name: "New", Email: "new@example.com"}, faultAccept)
			return gave(inv.Token != "", err)
		},
		"resend an invite": func(_ *testkit.App, s *auth.Service, u store.User) error {
			inv, err := s.ResendInvite(ctx, u.ID, faultAccept)
			return gave(inv.Token != "", err)
		},
		"login with remember": func(a *testkit.App, s *auth.Service, _ store.User) error {
			res, err := s.Login(ctx, guestSession(t, a), auth.LoginInput{Email: "who@example.com", Password: "password", IP: "192.0.2.1", Remember: true})
			return gave(res.Remember != "", err)
		},
		"logout": func(a *testkit.App, s *auth.Service, u store.User) error {
			now := a.User(t, u.ID)
			return s.Logout(ctx, signIn(t, a, u), &now)
		},
		"remember a device": func(_ *testkit.App, s *auth.Service, u store.User) error {
			token, _, err := s.RememberDevice(ctx, u.ID)
			return gave(token != "", err)
		},
		"new recovery codes": func(_ *testkit.App, s *auth.Service, u store.User) error {
			codes, err := s.RegenerateRecoveryCodes(ctx, u.ID, nil)
			return gave(codes != nil, err)
		},
		"make recovery codes": func(_ *testkit.App, s *auth.Service, _ store.User) error {
			codes, err := s.GenerateRecoveryCodes()
			return gave(codes != nil, err)
		},
		"enable two-factor": func(_ *testkit.App, s *auth.Service, u store.User) error {
			codes, err := s.EnableTwoFactor(ctx, u.ID, store.TwoFactorAuthenticator, "JBSWY3DPEHPK3PXP", nil)
			return gave(codes != nil, err)
		},
		"email a code": func(_ *testkit.App, s *auth.Service, u store.User) error {
			code, err := s.IssueEmailCode(ctx, u)
			return gave(code != "", err)
		},
		"reset a password": func(_ *testkit.App, s *auth.Service, u store.User) error {
			return s.ResetPassword(ctx, u.ID, "a-new-password-1")
		},
		"spend a recovery code": func(a *testkit.App, s *auth.Service, u store.User) error {
			ok, err := s.SpendRecoveryCode(ctx, a.User(t, u.ID), "AAAAA-BBBBB")
			return gave(ok, err)
		},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			a.CreateUser(t, "admin@example.com", store.RoleAdmin)
			u := a.CreateUser(t, "who@example.com", store.RoleMember, testkit.NoRememberToken(),
				testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes("AAAAA-BBBBB", "CCCCC-DDDDD"))
			if name == "logout" {
				mustExec(t, a, `UPDATE users SET remember_token = 'token-to-cycle' WHERE id = ?`, u.ID)
				u = a.User(t, u.ID)
			}
			if name == "resend an invite" {
				inviteInsert(t, a, u.ID, inviteToken('a'), a.Clock().Now().Add(48*time.Hour))
			}
			r := &flakyRand{}
			s := serviceOn(t, a, r)
			for n := 0; ; n++ {
				if n > 1000 {
					t.Fatal("the operation never ran through")
				}
				a.Clock().Advance(61 * time.Second)
				// A logout's signed-in session is the test's own write.
				before := ""
				if name != "logout" {
					before = stored(t, a)
				}
				r.left, r.failed = n, false
				err := run(a, s, u)
				if !r.failed {
					if err != nil || n == 0 {
						t.Fatalf("after %d reads: %v", n, err)
					}
					return
				}
				if !errors.Is(err, errNoRandom) {
					t.Fatalf("read %d failed, the operation answered %v", n+1, err)
				}
				if name != "logout" && stored(t, a) != before {
					t.Fatalf("read %d failed and something was written", n+1)
				}
			}
		})
	}
}

// What is stored names the user by its decimal id, so a deploy reads what
// the last one wrote.
func TestStoredForms_NameTheUserInDecimal(t *testing.T) {
	ctx := context.Background()
	a := testkit.New(t)
	var u store.User
	for i := range 12 {
		u = a.CreateUser(t, fmt.Sprintf("u%d@example.com", i), store.RoleMember)
	}
	if u.ID != 12 {
		t.Fatalf("user %d", u.ID)
	}
	key := testKey(t)
	s := serviceOn(t, a, rand.Reader)

	code, err := s.IssueEmailCode(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(secret.MAC(key.Subkey(secret.LabelEmailCode), "12", code))
	if got, ok := kv(t, a, "two_factor_code:12"); !ok || got != want {
		t.Errorf("the emailed code is stored as %q, %v", got, ok)
	}

	if _, err := s.ReserveChallenge(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	blocked, _, err := store.TooManyAttempts(ctx, a.Store.Read(), "two_factor_challenge:12", 1, a.Clock().Now())
	if err != nil || !blocked {
		t.Errorf("the challenge is not counted under the user's key: %v, %v", blocked, err)
	}

	if _, err := s.EnableTwoFactor(ctx, u.ID, store.TwoFactorAuthenticator, "JBSWY3DPEHPK3PXP", nil); err != nil {
		t.Fatal(err)
	}
	row := a.User(t, u.ID)
	box, err := secret.NewBox(rand.Reader, key)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := box.Open(row.TwoFactorSecret.V, "users.two_factor_secret:12"); err != nil || string(plain) != "JBSWY3DPEHPK3PXP" {
		t.Errorf("the TOTP secret does not open for users.two_factor_secret:12: %v", err)
	}
	if _, err := box.Open(row.TwoFactorRecoveryCodes.V, "users.two_factor_recovery_codes:12"); err != nil {
		t.Errorf("the recovery codes do not open for users.two_factor_recovery_codes:12: %v", err)
	}

	mac := secret.MAC(key.Subkey(secret.LabelRemember), "12", row.RememberToken.V, row.Password)
	if got := s.RememberValue(row); got != "12|"+base64.RawURLEncoding.EncodeToString(mac) {
		t.Errorf("remember cookie %q", got)
	}
	// Laravel's recaller lifetime.
	if auth.RememberMaxAge != 576000*time.Minute {
		t.Errorf("the remember cookie lives %v", auth.RememberMaxAge)
	}
}

func TestTwoFactorEnabled_NeedsMethodAndConfirmation(t *testing.T) {
	for _, c := range []struct{ method, confirmed bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		u := store.User{}
		u.TwoFactorMethod.Valid, u.TwoFactorConfirmedAt.Valid = c.method, c.confirmed
		if got := auth.TwoFactorEnabled(u); got != (c.method && c.confirmed) {
			t.Errorf("method %v, confirmed %v: %v", c.method, c.confirmed, got)
		}
	}
}

func TestDisableTwoFactor_ClearsAnyColumnOnItsOwn(t *testing.T) {
	a, s := setup(t)
	u := a.CreateUser(t, "u@example.com", store.RoleMember)
	for column, value := range map[string]string{
		"two_factor_method":         "email",
		"two_factor_secret":         "left-over",
		"two_factor_recovery_codes": "left-over",
		"two_factor_confirmed_at":   "2026-01-01 00:00:00",
	} {
		mustExec(t, a, `UPDATE users SET `+column+` = ? WHERE id = ?`, value, u.ID)
		if err := s.DisableTwoFactor(context.Background(), u.ID); err != nil {
			t.Fatal(err)
		}
		row := a.User(t, u.ID)
		if row.TwoFactorMethod.Valid || row.TwoFactorSecret.Valid || row.TwoFactorRecoveryCodes.Valid || row.TwoFactorConfirmedAt.Valid {
			t.Errorf("%s alone was left", column)
		}
	}
}

func TestVerify_UnreadableSecretSaysNo(t *testing.T) {
	a, s := setup(t)
	u := a.CreateUser(t, "u@example.com", store.RoleMember)
	mustExec(t, a, `UPDATE users SET two_factor_method = 'authenticator', two_factor_secret = 'k1:nothing' WHERE id = ?`, u.ID)
	ok, err := s.Verify(context.Background(), a.User(t, u.ID), "123456")
	if ok || err == nil {
		t.Errorf("verify = %v, %v", ok, err)
	}
}

func TestRecovery_AColumnThatDoesNotReadSpendsNothing(t *testing.T) {
	ctx := context.Background()
	a, s := setup(t)
	u := a.CreateUser(t, "u@example.com", store.RoleMember,
		testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes("ZZZZZ-ZZZZZ", "CCCCC-DDDDD"))

	ended, cancel := context.WithCancel(ctx)
	cancel()
	if ok, err := s.SpendRecoveryCode(ended, u, "ZZZZZ-ZZZZZ"); ok || !errors.Is(err, context.Canceled) {
		t.Errorf("an ended request: %v, %v", ok, err)
	}
	// strtoupper reaches the end of the alphabet.
	if ok, err := s.SpendRecoveryCode(ctx, u, "zzzzz-zzzzz"); !ok || err != nil {
		t.Errorf("lower case: %v, %v", ok, err)
	}

	// The column goes bad between the request's read and the Write.
	read := a.User(t, u.ID)
	mustExec(t, a, `UPDATE users SET two_factor_recovery_codes = 'k1:nothing' WHERE id = ?`, u.ID)
	if ok, err := s.SpendRecoveryCode(ctx, read, "CCCCC-DDDDD"); ok || err == nil {
		t.Errorf("a column gone bad under the Write: %v, %v", ok, err)
	}
	if ok, err := s.SpendRecoveryCode(ctx, a.User(t, u.ID), "CCCCC-DDDDD"); ok || err == nil {
		t.Errorf("a column that does not open: %v, %v", ok, err)
	}
	box, err := secret.NewBox(rand.Reader, testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal([]byte(`{"not":"a list"}`), fmt.Sprintf("users.two_factor_recovery_codes:%d", u.ID))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, a, `UPDATE users SET two_factor_recovery_codes = ? WHERE id = ?`, sealed, u.ID)
	if n, err := s.RecoveryCodesLeft(a.User(t, u.ID)); err == nil {
		t.Errorf("%d codes left in a column that is no list", n)
	}
}

// A password that cannot be hashed, or a request that ended while it waited,
// changes nothing and says so.
func TestPasswordSteps_AFailedHashIsReported(t *testing.T) {
	ctx := context.Background()
	a, s := setup(t)
	a.CreateUser(t, "admin@example.com", store.RoleAdmin)
	u := a.CreateUser(t, "u@example.com", store.RoleMember)
	sess := signIn(t, a, u)
	before := stored(t, a)
	const nul = "pass\x00word-long-enough"
	if err := s.ResetPassword(ctx, u.ID, nul); !errors.Is(err, auth.ErrNulByte) {
		t.Errorf("reset: %v", err)
	}
	if err := s.ChangePassword(ctx, sess, u, nul); !errors.Is(err, auth.ErrNulByte) {
		t.Errorf("change: %v", err)
	}
	if row, err := s.LogOutOtherDevices(ctx, sess, u, nul, ""); !errors.Is(err, auth.ErrNulByte) || row.ID != 0 {
		t.Errorf("log out other devices: %d, %v", row.ID, err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if hashes, err := s.HashRecoveryCodes(ended, []string{"a"}); err == nil || hashes != nil {
		t.Errorf("hashing codes: %v, %v", hashes, err)
	}
	if codes, err := s.RegenerateRecoveryCodes(ended, u.ID, nil); !errors.Is(err, context.Canceled) || codes != nil {
		t.Errorf("new codes: %v", err)
	}
	if codes, err := s.EnableTwoFactor(ended, u.ID, store.TwoFactorEmail, "", nil); !errors.Is(err, context.Canceled) || codes != nil {
		t.Errorf("enable: %v", err)
	}
	if inv, err := s.Invite(ended, auth.NewInvite{Name: "N", Email: "n@example.com"}, faultAccept); !errors.Is(err, context.Canceled) || inv.ID != 0 {
		t.Errorf("invite: %v", err)
	}
	if stored(t, a) != before {
		t.Error("something was written")
	}
}

// endingHasher is bcrypt whose comparison outlives the request.
type endingHasher struct {
	auth.Bcrypt
	end    func()
	hashed []int
}

func (h *endingHasher) Hash(pw []byte, cost int) (string, error) {
	h.hashed = append(h.hashed, len(pw))
	return h.Bcrypt.Hash(pw, cost)
}

func (h *endingHasher) Compare(string, []byte) bool {
	h.end()
	return false
}

func TestLogin_ARequestThatEndedIsNotSignedIn(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a, s := setup(t, testkit.WithHasher(&endingHasher{end: cancel}))
	a.CreateUser(t, "u@example.com", store.RoleMember)
	sess := guestSession(t, a)
	res, err := s.Login(ctx, sess, auth.LoginInput{Email: "u@example.com", Password: "password", IP: "192.0.2.1"})
	if !errors.Is(err, context.Canceled) || res.User.ID != 0 || sess.UserID != 0 {
		t.Errorf("login = %d, %v", res.User.ID, err)
	}
}

func TestInvite_TokenAndStubLengths(t *testing.T) {
	h := &endingHasher{}
	a, s := setup(t, testkit.WithHasher(h))
	inv, err := s.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "n@example.com"}, inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(inv.Token)
	// Str::random(64) and Str::random(40).
	if len(inv.Token) != 64 || len(h.hashed) != 1 || h.hashed[0] != 40 {
		t.Errorf("a token of %d, stub passwords of %v", len(inv.Token), h.hashed)
	}
}

func TestRefusals_SayWhy(t *testing.T) {
	ctx := context.Background()
	a, s := setup(t)
	a.CreateUser(t, "admin@example.com", store.RoleAdmin)
	u := a.CreateUser(t, "u@example.com", store.RoleMember)
	if _, err := s.Invite(ctx, auth.NewInvite{Name: "N", Email: "admin@example.com"}, inviteURL); !errors.Is(err, auth.ErrEmailTaken) {
		t.Errorf("invite a taken address: %v", err)
	}
	if len(a.Mail().Sent()) != 0 {
		t.Error("mail went to a taken address")
	}
	if err := s.UpdateProfile(ctx, u, "U", "admin@example.com"); !errors.Is(err, auth.ErrEmailTaken) {
		t.Errorf("take another's address: %v", err)
	}
	if _, err := s.ResendInvite(ctx, 999, inviteURL); !errors.Is(err, store.ErrNoUser) {
		t.Errorf("resend to nobody: %v", err)
	}
	if changed, err := s.ChangeRole(ctx, u.ID, "owner"); changed || err == nil {
		t.Errorf("an unknown role: %v, %v", changed, err)
	}

	inv := inviteInsert(t, a, u.ID, inviteToken('a'), a.Clock().Now().Add(time.Hour))
	mustExec(t, a, `UPDATE user_invites SET expires_at = 'soon' WHERE id = ?`, inv.ID)
	if _, _, ok, err := s.InviteByToken(ctx, inv.Token); ok || err == nil {
		t.Errorf("an invite with no readable expiry: %v, %v", ok, err)
	}

	// A deactivation keeps neither a session nor a device, either one on
	// its own.
	sess := signIn(t, a, u)
	for name, keep := range map[string]auth.Keep{"session": {Session: sess}, "device": {DeviceHash: auth.DeviceHash("d")}} {
		var epoch int64
		err := a.Store.Write(ctx, func(tx *store.Tx) (err error) {
			epoch, err = s.Revoke(tx.Context(), tx, u.ID, auth.Revocation{Deactivate: true}, keep)
			return err
		})
		if err == nil || epoch != 0 || a.User(t, u.ID).DeactivatedAt.Valid {
			t.Errorf("a deactivation keeping a %s: epoch %d, %v", name, epoch, err)
		}
	}

	// PHP's falsy strings are no device token, whatever is stored.
	write(t, a, func(tx *store.Tx) error {
		return store.InsertDevice(tx.Context(), tx, u.ID, auth.DeviceHash("0"), a.Clock().Now().Add(time.Hour), a.Clock().Now())
	})
	if ok, err := s.CheckRememberedDevice(ctx, u.ID, "0"); ok || err != nil {
		t.Errorf(`the token "0": %v, %v`, ok, err)
	}
}

func TestRememberDays_AFailedReadIsLogged(t *testing.T) {
	faults := &storetest.Faults{}
	a, s := setup(t, testkit.WithDriver(faults.Driver()))
	const warning = "reading the remember days failed"
	if days := s.RememberDays(context.Background()); days != 30 || strings.Contains(a.Logs(), warning) {
		t.Fatalf("%d days, log %q", days, a.Logs())
	}
	faults.FailCall(1)
	days := s.RememberDays(context.Background())
	if !faults.Disarm() || days != 30 || !strings.Contains(a.Logs(), warning) {
		t.Errorf("%d days, log %q", days, a.Logs())
	}
}

// When the mail fails and the invite cannot be taken back either, both
// failures are reported and logged.
func TestInvite_AFailedUndoIsReported(t *testing.T) {
	faults := &storetest.Faults{}
	a, s := setup(t, testkit.WithDriver(faults.Driver()))
	a.CreateUser(t, "admin@example.com", store.RoleAdmin)
	outage := errors.New("SMTP outage")
	for n := 1; ; n++ {
		if n > 100 {
			t.Fatal("the undo never ran through")
		}
		a.Mail().OnSend(func(m mail.Message) error {
			// The logged failure is mailed to the maintainer too.
			if m.To.Email == "admin@example.com" {
				return nil
			}
			faults.FailCall(n)
			return outage
		})
		// The last failure's error mail reads the database after the call
		// that logged it, and would take the armed failure.
		a.DrainErrorMail(t)
		_, err := s.Invite(context.Background(), auth.NewInvite{Name: "N", Email: fmt.Sprintf("n%d@example.com", n)}, inviteURL)
		failed := faults.Disarm()
		if !errors.Is(err, outage) {
			t.Fatalf("call %d: %v, want the send error", n, err)
		}
		if !failed {
			if n == 1 {
				t.Fatal("the undo made no database call")
			}
			return
		}
		if !errors.Is(err, storetest.ErrFault) || !strings.Contains(a.Logs(), "undoing a failed invite") {
			t.Fatalf("call %d of the undo failed: %v", n, err)
		}
	}
}

// The index is the last word on an address: a row that took it after the
// check reads as taken, not as a failed invite. A trigger stands in for that
// row, which the single writer otherwise keeps out.
func TestInvite_AnAddressTheIndexRefusesIsTaken(t *testing.T) {
	a, s := setup(t)
	mustExec(t, a, `CREATE TRIGGER rival BEFORE INSERT ON users BEGIN
		INSERT INTO users (name, email, password) VALUES ('First', NEW.email, 'x'); END`)
	_, err := s.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "twice@example.com"}, inviteURL)
	if !errors.Is(err, auth.ErrEmailTaken) || len(a.Mail().Sent()) != 0 {
		t.Fatalf("%v, %d mails", err, len(a.Mail().Sent()))
	}
}
