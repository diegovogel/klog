package auth_test

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// A revocation that commits after the password was checked and before the
// login's Write: the session keeps the epoch of the row it checked (D40),
// so it is stale at its next request.
func TestLogin_RacingRevokeDiesNextRequest(t *testing.T) {
	rec := &loginRecorder{}
	a, svc := setup(t, testkit.WithHasher(rec))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	var once sync.Once
	rec.onCompare = func() { once.Do(func() { revoke(t, a, u.ID, auth.Revocation{}) }) }

	sess := guestSession(t, a)
	if _, err := svc.Login(context.Background(), sess, auth.LoginInput{Email: u.Email, Password: "secret123", IP: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	if sess.AuthEpoch != 0 || a.User(t, u.ID).SessionEpoch != 1 {
		t.Fatalf("session epoch %d, row epoch %d", sess.AuthEpoch, a.User(t, u.ID).SessionEpoch)
	}
	next, ok := reload(t, a, sess)
	if !ok || !auth.Stale(next, a.User(t, u.ID)) {
		t.Error("the session survived the revocation that raced its login")
	}
}

// A remember-me login racing a deactivation (which cycles remember_token)
// must not issue a cookie over the deactivation's new token: PHP builds the
// recaller from the model it checked, so the cycle kills that cookie, and
// it must stay dead after the user is reactivated. With an empty stored
// token PHP would overwrite the cycle; Go leaves it and the cookie is dead.
func TestLogin_RememberRacingDeactivationDiesAfterReactivation(t *testing.T) {
	for name, opt := range map[string]testkit.UserOption{
		"stored token": testkit.RememberToken("token-the-login-read"),
		"empty token":  testkit.NoRememberToken(),
	} {
		t.Run(name, func(t *testing.T) {
			rec := &loginRecorder{}
			a, svc := setup(t, testkit.WithHasher(rec))
			u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"), opt)
			var once sync.Once
			rec.onCompare = func() {
				once.Do(func() {
					revoke(t, a, u.ID, auth.Revocation{Deactivate: true, CycleToken: true, DeleteDevices: true})
				})
			}
			res, err := svc.Login(context.Background(), guestSession(t, a), auth.LoginInput{
				Email: u.Email, Password: "secret123", IP: "192.0.2.1", Remember: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if name == "empty token" && res.Remember != "" {
				t.Errorf("a login that lost the token fill to a revocation set a remember cookie (D57)")
			}
			if err := svc.Reactivate(context.Background(), u.ID); err != nil {
				t.Fatal(err)
			}
			if _, _, ok, err := svc.LoginByRemember(context.Background(), guestSession(t, a), res.Remember); err != nil || ok {
				t.Errorf("the cookie of a login that raced the deactivation signs in after reactivation (ok %v, err %v)", ok, err)
			}
		})
	}
}

// D18: the attempt is reserved before any bcrypt, so ten parallel attempts
// with a wrong password run at most five comparisons; the rest are
// throttled without one.
func TestLogin_ThrottleReservedBeforeBcrypt(t *testing.T) {
	rec := &loginRecorder{}
	a, svc := setup(t, testkit.WithHasher(rec))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	var throttled, failed atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			sess := guestSession(t, a)
			_, err := svc.Login(context.Background(), sess, auth.LoginInput{Email: u.Email, Password: "wrong", IP: "192.0.2.1"})
			var te *auth.ThrottledError
			switch {
			case errors.As(err, &te):
				throttled.Add(1)
			case errors.Is(err, auth.ErrFailed):
				failed.Add(1)
			default:
				t.Errorf("err = %v", err)
			}
		})
	}
	wg.Wait()
	if n := len(rec.Steps()); n > 5 || failed.Load() != 5 || throttled.Load() != 5 {
		t.Errorf("%d comparisons, %d failed, %d throttled; want 5, 5, 5", n, failed.Load(), throttled.Load())
	}
}

// The throttle message carries availableIn, and a success clears the key.
func TestLogin_ThrottleSecondsAndClear(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	for range 4 {
		if _, err := loginTry(t, a, u.Email, "wrong"); !errors.Is(err, auth.ErrFailed) {
			t.Fatal(err)
		}
	}
	if _, err := loginTry(t, a, u.Email, "secret123"); err != nil {
		t.Fatal(err)
	}
	// Cleared: five more failures before the throttle.
	for range 5 {
		if _, err := loginTry(t, a, u.Email, "wrong"); !errors.Is(err, auth.ErrFailed) {
			t.Fatal(err)
		}
	}
	a.Clock().Advance(15e9)
	_, err := svc.Login(context.Background(), guestSession(t, a), auth.LoginInput{Email: strings.ToUpper(u.Email), Password: "secret123", IP: "192.0.2.1"})
	if err == nil || err.Error() != "Too many login attempts. Please try again in 45 seconds." {
		t.Fatalf("err = %v", err)
	}
	// Another IP is another key.
	if _, err := svc.Login(context.Background(), guestSession(t, a), auth.LoginInput{Email: u.Email, Password: "secret123", IP: "192.0.2.2"}); err != nil {
		t.Fatal(err)
	}
}

// A key that is already blocked is answered from the read pool: neither
// the login throttle nor the challenge limiter waits for the single writer
// to refuse an attempt it will not count.
func TestThrottle_BlockedKeyNeedsNoWriter(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	for range 5 {
		if _, err := loginTry(t, a, u.Email, "wrong"); !errors.Is(err, auth.ErrFailed) {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for range 5 {
		if _, err := svc.ReserveChallenge(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	sess := guestSession(t, a)
	release := holdWriter(t, a)
	defer release()
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var te *auth.ThrottledError
	if _, err := svc.Login(short, sess, auth.LoginInput{Email: u.Email, Password: "secret123", IP: "192.0.2.1"}); !errors.As(err, &te) {
		t.Errorf("login on a blocked key while the writer is busy: %v, want the throttle", err)
	}
	if allowed, err := svc.ReserveChallenge(short, u.ID); err != nil || allowed {
		t.Errorf("challenge on a blocked key while the writer is busy: allowed %v, %v", allowed, err)
	}
}

// queueRecallerCookie runs after rehashPasswordIfRequired: the cookie is
// made over the new hash, and over the token stored before when there was
// one (ensureRememberTokenIsSet only fills an empty one).
func TestLogin_RememberCookieUsesRehashedPassword(t *testing.T) {
	a, svc := setup(t)
	outdated, err := auth.Bcrypt{}.Hash([]byte("secret123"), 5)
	if err != nil {
		t.Fatal(err)
	}
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.PasswordHash(outdated), testkit.RememberToken("kept-token"))
	sess := guestSession(t, a)
	res, err := svc.Login(context.Background(), sess, auth.LoginInput{Email: u.Email, Password: "secret123", IP: "192.0.2.1", Remember: true})
	if err != nil {
		t.Fatal(err)
	}
	stored := a.User(t, u.ID)
	if stored.Password == outdated || stored.RememberToken.V != "kept-token" {
		t.Fatalf("stored %q, token %q", stored.Password, stored.RememberToken.V)
	}
	if res.Remember != svc.RememberValue(stored) {
		t.Error("the cookie is not the one the stored row matches")
	}
	_, mac, _ := svc.ParseRemember(res.Remember)
	if ok, _ := svc.RememberMatches(stored, mac); !ok {
		t.Error("the cookie does not match the stored row")
	}
}

// ensureRememberTokenIsSet: an empty token (NULL, "" or "0") is replaced by
// 60 characters, without touching updated_at; no remember, no cookie and no
// token.
func TestLogin_RememberSetsAnEmptyTokenOnly(t *testing.T) {
	for name, opt := range map[string]testkit.UserOption{
		"NULL": testkit.NoRememberToken(), "empty": testkit.RememberToken(""), "zero": testkit.RememberToken("0"),
	} {
		t.Run(name, func(t *testing.T) {
			a, svc := setup(t)
			u := a.CreateUser(t, "ana@example.test", store.RoleMember, opt)
			a.Clock().Advance(5e9)
			res, err := svc.Login(context.Background(), guestSession(t, a), auth.LoginInput{Email: u.Email, Password: "password", IP: "192.0.2.1"})
			if err != nil || res.Remember != "" || a.User(t, u.ID).RememberToken != u.RememberToken {
				t.Fatalf("without remember: %+v, %v", res, err)
			}
			res, err = svc.Login(context.Background(), guestSession(t, a), auth.LoginInput{Email: u.Email, Password: "password", IP: "192.0.2.1", Remember: true})
			if err != nil {
				t.Fatal(err)
			}
			stored := a.User(t, u.ID)
			if len(stored.RememberToken.V) != 60 || stored.UpdatedAt != u.UpdatedAt || res.Remember != svc.RememberValue(stored) {
				t.Errorf("token %q, updated_at %v (was %v)", stored.RememberToken.V, stored.UpdatedAt, u.UpdatedAt)
			}
			a.Sensitive(stored.RememberToken.V, res.Remember)
		})
	}
}

// The email is matched exactly (BINARY), as Eloquent on SQLite.
func TestLogin_EmailMatchedExactly(t *testing.T) {
	a, _ := setup(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	got, err := loginTry(t, a, strings.ToUpper(u.Email), "password")
	loginWantFailed(t, a, got, err)
}

// A NUL byte in a password that needs a rehash is Laravel's "Bcrypt hashing
// not supported." (a 500), after the timebox, with nobody signed in. D53:
// the attempt was reserved before the check, so Go counts it (PHP counts
// only a failed check): four more failures reach the lockout.
func TestLogin_RehashOfANulPasswordFails(t *testing.T) {
	a, svc := setup(t)
	outdated, err := auth.Bcrypt{}.Hash([]byte("secret"), 5)
	if err != nil {
		t.Fatal(err)
	}
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.PasswordHash(outdated))
	sess := guestSession(t, a)
	_, err = svc.Login(context.Background(), sess, auth.LoginInput{Email: u.Email, Password: "secret\x00more", IP: "192.0.2.1"})
	if !errors.Is(err, auth.ErrNulByte) || err.Error() != "Bcrypt hashing not supported." || sess.UserID != 0 {
		t.Errorf("err = %v, signed in as %d", err, sess.UserID)
	}
	for range 4 {
		if _, err := loginTry(t, a, u.Email, "wrong"); !errors.Is(err, auth.ErrFailed) {
			t.Fatal(err)
		}
	}
	var te *auth.ThrottledError
	if _, err := loginTry(t, a, u.Email, "secret"); !errors.As(err, &te) {
		t.Errorf("after the 500 and four failures: %v, want the lockout (D53)", err)
	}
}

func TestLoginByRemember_SignsInAtTheRowEpoch(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	revoke(t, a, u.ID, auth.Revocation{})
	revoke(t, a, u.ID, auth.Revocation{})
	row := a.User(t, u.ID)
	sess := guestSession(t, a)
	got, cycled, ok, err := svc.LoginByRemember(context.Background(), sess, svc.RememberValue(row))
	if err != nil || !ok || got.ID != u.ID || cycled != "" {
		t.Fatalf("LoginByRemember = %d, %q, %v, %v", got.ID, cycled, ok, err)
	}
	if sess.UserID != u.ID || sess.AuthEpoch != 2 || sess.TwoFactorOK {
		t.Errorf("session %+v", sess)
	}
	if _, ok := reload(t, a, sess); !ok {
		t.Error("the signed-in session was not stored")
	}
}

func TestLoginByRemember_RefusesWithoutSigningIn(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	other := a.CreateUser(t, "bo@example.test", store.RoleMember, testkit.RememberToken("other-token"))
	valid := svc.RememberValue(a.User(t, u.ID))
	for name, cookie := range map[string]string{
		"garbage":       "not-a-cookie",
		"unknown id":    "999|" + strings.SplitN(valid, "|", 2)[1],
		"another user":  svc.RememberValue(a.User(t, other.ID))[:2] + strings.SplitN(valid, "|", 2)[1],
		"empty":         "",
		"truncated mac": valid[:len(valid)-1],
	} {
		sess := guestSession(t, a)
		_, _, ok, err := svc.LoginByRemember(context.Background(), sess, cookie)
		if ok || err != nil || sess.UserID != 0 {
			t.Errorf("%s: ok %v, err %v, signed in as %d", name, ok, err, sess.UserID)
		}
	}
	// A deactivated user is signed in: retrieveByToken does not look.
	write(t, a, func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `UPDATE users SET deactivated_at = '2026-01-01 00:00:00' WHERE id = ?`, u.ID)
		return err
	})
	if _, _, ok, err := svc.LoginByRemember(context.Background(), guestSession(t, a), valid); !ok || err != nil {
		t.Errorf("a deactivated user's valid cookie: %v, %v", ok, err)
	}
}

// A cookie issued under a previous secret is accepted and re-issued under
// the current one.
func TestLoginByRemember_PreviousKeyCycled(t *testing.T) {
	encoded := base64.StdEncoding.EncodeToString([]byte("login-previous-secret-not-real-!"))
	previous, err := secret.ParseKey(secret.New(encoded))
	if err != nil {
		t.Fatal(err)
	}
	a, svc := setup(t, testkit.WithEnv("KLOG_PREVIOUS_SECRETS="+encoded))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	row := a.User(t, u.ID)
	old := auth.New(auth.Options{Now: a.Clock().Now, Rand: strings.NewReader(""), RememberKeys: [][]byte{previous.Subkey(secret.LabelRemember)}})
	issued := old.RememberValue(row)
	_, cycled, ok, err := svc.LoginByRemember(context.Background(), guestSession(t, a), issued)
	if err != nil || !ok || cycled != svc.RememberValue(row) || cycled == issued {
		t.Errorf("ok %v, err %v, cycled %q", ok, err, cycled)
	}
}

func TestLogout_CyclesANonEmptyTokenAndInvalidates(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	sess := signIn(t, a, u)
	oldID, oldToken := sess.ID(), sess.Token()
	a.Clock().Advance(5e9)
	if err := svc.Logout(context.Background(), sess, &u); err != nil {
		t.Fatal(err)
	}
	stored := a.User(t, u.ID)
	if stored.RememberToken.V == "recaller-token" || len(stored.RememberToken.V) != 60 || stored.UpdatedAt != u.UpdatedAt {
		t.Errorf("token %q, updated_at %v (was %v)", stored.RememberToken.V, stored.UpdatedAt, u.UpdatedAt)
	}
	a.Sensitive(stored.RememberToken.V)
	if sess.UserID != 0 || sess.ID() == oldID || sess.Token() == oldToken || sessionRows(t, a, u.ID) != 0 {
		t.Errorf("session after logout %+v", sess)
	}

	// An empty token stays empty.
	v := a.CreateUser(t, "bo@example.test", store.RoleMember, testkit.NoRememberToken())
	if err := svc.Logout(context.Background(), signIn(t, a, v), &v); err != nil {
		t.Fatal(err)
	}
	if got := a.User(t, v.ID).RememberToken; got.Valid {
		t.Errorf("an empty token became %q", got.V)
	}
}

func TestDemoLogin_OnlyTheActiveAccount(t *testing.T) {
	a, svc := setup(t)
	if _, err := svc.DemoLogin(context.Background(), guestSession(t, a), "demo@example.test"); !errors.Is(err, auth.ErrDemoUnavailable) {
		t.Fatalf("missing account: %v", err)
	}
	u := a.CreateUser(t, "demo@example.test", store.RoleAdmin)
	revoke(t, a, u.ID, auth.Revocation{})
	sess := guestSession(t, a)
	got, err := svc.DemoLogin(context.Background(), sess, "demo@example.test")
	if err != nil || got.ID != u.ID || sess.UserID != u.ID || sess.AuthEpoch != 1 {
		t.Fatalf("DemoLogin = %d, %v; session %+v", got.ID, err, sess)
	}
	d := a.CreateUser(t, "off@example.test", store.RoleAdmin, testkit.Deactivated())
	if _, err := svc.DemoLogin(context.Background(), guestSession(t, a), d.Email); !errors.Is(err, auth.ErrDemoUnavailable) {
		t.Errorf("deactivated account: %v", err)
	}
	if auth.ErrDemoUnavailable.Error() != "Demo account is not available." {
		t.Error("the 503 text changed")
	}
}
