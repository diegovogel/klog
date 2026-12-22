package web_test

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/Settings/AccountSettingsTest.php,
// LogOutOtherDevicesInvalidatesOtherSessionsTest.php,
// LogOutOtherDevicesPreservesCurrentTest.php and
// PasswordChangeRevokesOtherSessionsTest.php.

func TestAccountSettings_AccountUpdate_UpdatesNameWithoutPasswordWhenEmailIsUnchanged(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Patch(accountPath, url.Values{"name": {"New Name"}, "email": {u.Email}}).RedirectsTo(settingsPage)
	if got := a.User(t, u.ID).Name; got != "New Name" {
		t.Errorf("name %q", got)
	}
	cl.Get(settingsPage).Status(200).Contains("Account updated.").Contains(`value="New Name"`)
}

func TestAccountSettings_AccountUpdate_RequiresCurrentPasswordToChangeEmail(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Patch(accountPath, url.Values{"name": {u.Name}, "email": {"new@example.com"}}).SessionHasErrors("account", "current_password")
	if a.User(t, u.ID).Email == "new@example.com" {
		t.Error("the email changed")
	}
	cl.Get(settingsPage).Status(200).
		Contains("Your current password is required to change your email address.").Contains(`value="new@example.com"`)
}

func TestAccountSettings_AccountUpdate_UpdatesEmailWithCorrectCurrentPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Patch(accountPath, url.Values{"name": {u.Name}, "email": {"new@example.com"}, "current_password": {"password"}}).
		RedirectsTo(settingsPage)
	if got := a.User(t, u.ID).Email; got != "new@example.com" {
		t.Errorf("email %q", got)
	}
}

func TestAccountSettings_AccountUpdate_RejectsEmailAlreadyInUse(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	cl.Patch(accountPath, url.Values{"name": {u.Name}, "email": {"taken@example.com"}, "current_password": {"password"}}).
		SessionHasErrors("account", "email")
	if a.User(t, u.ID).Email != u.Email {
		t.Error("the email changed")
	}
}

func TestAccountSettings_AccountUpdate_RejectsAnotherUserSEmailInOtherLetterCase(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	cl.Patch(accountPath, url.Values{"name": {u.Name}, "email": {"Taken@Example.com"}, "current_password": {"password"}}).
		SessionHasErrors("account", "email")
	if msg := pageError(cl, "account", "email"); msg != "The email has already been taken." {
		t.Errorf("message %q", msg)
	}
	if a.User(t, u.ID).Email != u.Email {
		t.Error("the email changed")
	}
}

func TestAccountSettings_AccountUpdate_LetsAUserChangeTheLetterCaseOfTheirOwnEmail(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	const email = "Sam@example.test"
	cl.Patch(accountPath, url.Values{"name": {u.Name}, "email": {email}, "current_password": {"password"}}).
		RedirectsTo(settingsPage)
	if got := a.User(t, u.ID).Email; got != email {
		t.Errorf("email %q", got)
	}
}

func TestAccountSettings_AccountUpdate_SavesAnUnchangedEmailThatAnotherAccountHasInOtherLetterCase(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	a.CreateUser(t, "Sam@example.test", store.RoleMember)
	cl.Patch(accountPath, url.Values{"name": {"New Name"}, "email": {u.Email}}).RedirectsTo(settingsPage)
	if got := a.User(t, u.ID).Name; got != "New Name" || pageError(cl, "account", "email") != "" {
		t.Errorf("name %q, error %q", got, pageError(cl, "account", "email"))
	}
}

// D124: the write looks again, so an address taken after the rules ran is
// refused.
func TestSettings_AccountAddressTakenAtTheWrite(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "sam@example.test", store.RoleMember)
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	err := a.Auth().UpdateProfile(context.Background(), u, u.Name, "Taken@Example.com")
	if !errors.Is(err, auth.ErrEmailTaken) || a.User(t, u.ID).Email != u.Email {
		t.Errorf("err %v, email %q", err, a.User(t, u.ID).Email)
	}
}

func TestAccountSettings_PasswordUpdate_ChangesPasswordWithCorrectCurrentPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	res := cl.Patch(passwordPath, passwordForm("password", "new-secret-1234")).RedirectsTo(settingsPage)
	if ck, ok := res.Cookie(auth.DeviceCookie); !ok || ck.MaxAge >= 0 {
		t.Error("the remembered-device cookie was not forgotten")
	}
	if !a.Auth().CheckPassword(context.Background(), a.User(t, u.ID), "new-secret-1234") {
		t.Error("the password did not change")
	}
	cl.Get(settingsPage).Status(200).Contains("Password updated.")
}

func TestAccountSettings_PasswordUpdate_RejectsWrongCurrentPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Patch(passwordPath, passwordForm("wrong-pass", "new-secret-1234")).SessionHasErrors("password", "current_password")
	if a.User(t, u.ID).Password != u.Password {
		t.Error("the password changed")
	}
	cl.Get(settingsPage).Status(200).Contains("That is not your current password.")
}

func TestAccountSettings_PasswordUpdate_RejectsMismatchedConfirmation(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	form := passwordForm("password", "new-secret-1234")
	form.Set("password_confirmation", "different")
	cl.Patch(passwordPath, form).SessionHasErrors("password", "password")
	if a.User(t, u.ID).Password != u.Password {
		t.Error("the password changed")
	}
}

func TestAccountSettings_LogOutOtherDevices_RequiresCurrentPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Post(logOutPath, url.Values{"password": {"wrong"}}).SessionHasErrors("logout_others", "password")
	if a.User(t, u.ID).SessionEpoch != u.SessionEpoch {
		t.Error("the epoch moved")
	}
}

func TestAccountSettings_LogOutOtherDevices_ClearsRememberedDevicesOnSuccess(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a, testkit.RememberedDevice("abc", a.Clock().Now().AddDate(0, 0, 10)))
	cl.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if got := deviceRows(t, a, u.ID); len(got) != 0 {
		t.Errorf("%d devices left", len(got))
	}
	cl.Get(settingsPage).Status(200).Contains("Other devices have been logged out.")
}

// deviceRows lists the token hashes of the user's remembered devices.
func deviceRows(t *testing.T, a *testkit.App, userID int64) []string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(),
		`SELECT token_hash FROM two_factor_remembered_devices WHERE user_id = ?`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// kickedOut checks that the client's next request is logged out.
func kickedOut(t *testing.T, cl *testkit.Client) {
	t.Helper()
	cl.Get("/").RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
}

func TestLogOutOtherDevicesInvalidatesOtherSessions_InvalidatesOtherBrowserSessionsWhileKeepingTheCurrentOneAlive(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	other := a.Client(t)
	other.ActingAs(u)
	cl.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if !a.User(t, u.ID).SessionInvalidatedAt.Valid {
		t.Error("session_invalidated_at is not set")
	}
	cl.Get("/").Status(200)
	kickedOut(t, other)
}

func TestLogOutOtherDevicesPreservesCurrent_PreservesTheCurrentTrustedDeviceWhenLoggingOutOtherDevices(t *testing.T) {
	a := testkit.New(t)
	expires := a.Clock().Now().AddDate(0, 0, 10)
	u, cl := settingsClient(t, a, testkit.RememberedDevice("current-token-value", expires),
		testkit.RememberedDevice("other-device-1", expires), testkit.RememberedDevice("other-device-2", expires))
	cl.SetCookie(auth.DeviceCookie, "current-token-value")
	cl.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if got := deviceRows(t, a, u.ID); !slices.Equal(got, []string{auth.DeviceHash("current-token-value")}) {
		t.Errorf("devices left: %d", len(got))
	}
}

func TestLogOutOtherDevicesPreservesCurrent_StillClearsAllDevicesWhenNoCurrentTrustedDeviceCookieIsPresent(t *testing.T) {
	a := testkit.New(t)
	expires := a.Clock().Now().AddDate(0, 0, 10)
	u, cl := settingsClient(t, a, testkit.RememberedDevice("one", expires), testkit.RememberedDevice("two", expires))
	cl.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if got := deviceRows(t, a, u.ID); len(got) != 0 {
		t.Errorf("%d devices left", len(got))
	}
}

func TestPasswordChangeRevokesOtherSessions_BumpsSessionInvalidatedAtCyclesRememberTokenAndClearsRememberedDevicesOnPasswordChange(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a, testkit.RememberToken("old-recaller"),
		testkit.RememberedDevice("device-token", a.Clock().Now().AddDate(0, 0, 10)))
	cl.Patch(passwordPath, passwordForm("password", "new-secret-1234")).RedirectsTo(settingsPage)
	got := a.User(t, u.ID)
	if !got.SessionInvalidatedAt.Valid || got.RememberToken.V == "old-recaller" || len(deviceRows(t, a, u.ID)) != 0 {
		t.Errorf("invalidated %v, token cycled %v", got.SessionInvalidatedAt.Valid, got.RememberToken.V != "old-recaller")
	}
}

func TestPasswordChangeRevokesOtherSessions_KeepsTheActorSessionAliveAfterPasswordChange(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Patch(passwordPath, passwordForm("password", "new-secret-1234")).RedirectsTo(settingsPage)
	cl.Get("/").Status(200)
	loginSignedInAs(t, cl, u.ID)
}

func TestPasswordChangeRevokesOtherSessions_KicksOtherSessionsOutAfterPasswordChange(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	other := a.Client(t)
	other.ActingAs(u)
	cl.Patch(passwordPath, passwordForm("password", "new-secret-1234")).RedirectsTo(settingsPage)
	kickedOut(t, other)
}

// Logging other devices out hashes the password again, which voids every
// remember cookie: this device's is issued again when it sent one.
func TestSettings_LogOutOtherDevicesReissuesTheRememberCookie(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "sam@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	cl, old := rememberClient(t, a, u)
	cl.Get(settingsPage).Status(200)
	res := cl.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	ck, ok := res.Cookie(auth.RememberCookie)
	if !ok || ck.Value == old || ck.MaxAge <= 0 {
		t.Fatal("no new remember cookie")
	}
	a.Sensitive(ck.Value)
	for value, signedIn := range map[string]bool{old: false, ck.Value: true} {
		device := client(t, a)
		device.SetCookie(auth.RememberCookie, value)
		device.Get("/")
		if got := device.Session().UserID == u.ID; got != signedIn {
			t.Errorf("new cookie %v signed in: %v", value == ck.Value, got)
		}
	}

	// A device that sent none gets none.
	_, plain := settingsSignIn(t, a, u)
	res = plain.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if _, ok := res.Cookie(auth.RememberCookie); ok {
		t.Error("a remember cookie was set for a device without one")
	}
}

// settingsSignIn is another client signed in as u.
func settingsSignIn(t *testing.T, a *testkit.App, u store.User) (store.User, *testkit.Client) {
	t.Helper()
	cl := a.Client(t)
	cl.ActingAs(a.User(t, u.ID))
	return u, cl
}

// revokingHasher is bcrypt with a hook before each new hash, which a password
// form makes after the gates passed the request and before its Write.
type revokingHasher struct {
	auth.Bcrypt
	before func()
}

func (h *revokingHasher) Hash(pw []byte, cost int) (string, error) {
	if h.before != nil {
		h.before()
	}
	return h.Bcrypt.Hash(pw, cost)
}

// A revocation that lands while a password form is being handled wins: the
// request is logged out as its next one would be, and writes nothing.
func TestSettings_PasswordFormsAfterAnotherRevocationAreLoggedOut(t *testing.T) {
	for name, send := range map[string]func(*testkit.Client) *testkit.Response{
		"password change": func(cl *testkit.Client) *testkit.Response {
			return cl.Patch(passwordPath, passwordForm("password", "new-secret-1234"))
		},
		"log out other devices": func(cl *testkit.Client) *testkit.Response {
			return cl.Post(logOutPath, url.Values{"password": {"password"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := &revokingHasher{}
			a := testkit.New(t, testkit.WithHasher(h))
			u, cl := settingsClient(t, a)
			h.before = func() {
				h.before = nil
				revokeVia(t, a, u.ID)
			}
			send(cl).RedirectsTo("/login")
			loginSignedInAs(t, cl, 0)
			if got := cl.Session().Errors("default").First("email"); got == "" {
				t.Error("no refusal on the login page")
			}
			if got := a.User(t, u.ID); got.Password != u.Password || got.SessionEpoch != 1 {
				t.Errorf("epoch %d, password changed %v", got.SessionEpoch, got.Password != u.Password)
			}
		})
	}
}

// onceHasher is bcrypt with a hook after the first comparison, which is the
// current_password rule of the request being handled.
type onceHasher struct {
	auth.Bcrypt
	after func()
}

func (h *onceHasher) Compare(hash string, pw []byte) bool {
	ok := h.Bcrypt.Compare(hash, pw)
	if f := h.after; f != nil {
		h.after = nil
		f()
	}
	return ok
}

// A form sent twice: the second request runs while the first is still
// checking the password, and moves the session to a new id. The first then
// changes nothing and signs nobody in a second time. It is sent on where the
// second was, with no cookie to replace the one the second set (D112).
func TestSettings_AFormSentTwiceChangesThingsOnce(t *testing.T) {
	for name, c := range map[string]struct {
		method, path string
		form         url.Values
		done         string
	}{
		"enable with email": {"POST", enablePath, url.Values{"method": {"email"}, "password": {"password"}}, settingsPage},
		"regenerate":        {"POST", codesPath, url.Values{"password": {"password"}}, settingsPage},
		"password change":   {"PATCH", passwordPath, passwordForm("password", "new-secret-1234"), settingsPage},
		"log out others":    {"POST", logOutPath, url.Values{"password": {"password"}}, settingsPage},
		"authenticator":     {"POST", enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}, setupPage},
	} {
		t.Run(name, func(t *testing.T) {
			h := &onceHasher{}
			a := testkit.New(t, testkit.WithHasher(h))
			u, cl := settingsClient(t, a)
			old, _ := cl.Cookie(session.CookieName)
			twin := a.Client(t)
			twin.SetCookie(session.CookieName, old)
			send := func(cl *testkit.Client) *testkit.Response {
				if c.method == "PATCH" {
					return cl.Patch(c.path, c.form)
				}
				return cl.Post(c.path, c.form)
			}
			var second *testkit.Response
			var between store.User
			h.after = func() {
				second = send(twin)
				between = a.User(t, u.ID)
			}
			first := send(cl)
			if second == nil || second.Code != 302 {
				t.Fatal("the second request did not run")
			}
			first.RedirectsTo(c.done)
			if got := first.Header.Values("Set-Cookie"); len(got) != 0 {
				t.Errorf("the late answer sets %d cookies", len(got))
			}
			if got := a.User(t, u.ID); got != between {
				t.Error("the first request wrote the user after the second")
			}
			var rows int
			if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM sessions WHERE user_id = ?`, u.ID).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 1 {
				t.Errorf("%d signed-in sessions", rows)
			}
			kicked := a.Client(t)
			kicked.SetCookie(session.CookieName, old)
			kicked.Get("/").RedirectsTo("/login")
		})
	}
}

// An array where the account form takes text: the page it sends back to
// still renders. The admin forms' cases come with those routes.
func TestSettings_AccountFormRendersAfterArrayInput(t *testing.T) {
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"name":  {url.Values{"name[]": {"a"}, "email": {"sam@example.test"}}, "The name field must be a string."},
		"email": {url.Values{"name": {"A"}, "email[]": {"a"}}, "The email field must be a valid email address."},
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			_, cl := settingsClient(t, a)
			cl.Patch(accountPath, c.form, "Referer", "http://localhost/settings").RedirectsTo(settingsPage)
			cl.Get(settingsPage).Status(200).Contains(c.want)
		})
	}
}

// failCommits makes every Write that inserts a session fail at its COMMIT, as
// a full disk would: a deferred foreign key that nothing satisfies.
func failCommits(t *testing.T, a *testkit.App) {
	t.Helper()
	for _, q := range []string{
		`CREATE TABLE commit_trap (user_id INTEGER REFERENCES users(id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TRIGGER commit_trap AFTER INSERT ON sessions BEGIN INSERT INTO commit_trap VALUES (-1); END`,
	} {
		err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), q)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A step that moves the session to a new id and then cannot commit leaves the
// old id in charge: nothing changed, so nobody is signed out.
func TestSettings_AFailedCommitKeepsTheSession(t *testing.T) {
	for name, send := range map[string]func(*testing.T, *testkit.App, *testkit.Client) *testkit.Response{
		"enable with email": func(_ *testing.T, _ *testkit.App, cl *testkit.Client) *testkit.Response {
			return cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}})
		},
		"authenticator": func(_ *testing.T, _ *testkit.App, cl *testkit.Client) *testkit.Response {
			return cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}})
		},
		"confirm": func(t *testing.T, a *testkit.App, cl *testkit.Client) *testkit.Response {
			openSetup(t, a, cl, testTOTPKey)
			code, err := auth.TOTPCode(testTOTPKey, a.Clock().Now())
			if err != nil {
				t.Fatal(err)
			}
			return cl.Post(confirmPath, url.Values{"code": {code}})
		},
		"regenerate": func(_ *testing.T, _ *testkit.App, cl *testkit.Client) *testkit.Response {
			return cl.Post(codesPath, url.Values{"password": {"password"}})
		},
		"password change": func(_ *testing.T, _ *testkit.App, cl *testkit.Client) *testkit.Response {
			return cl.Patch(passwordPath, passwordForm("password", "new-secret-1234"))
		},
		"log out others": func(_ *testing.T, _ *testkit.App, cl *testkit.Client) *testkit.Response {
			return cl.Post(logOutPath, url.Values{"password": {"password"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			u, cl := settingsClient(t, a)
			old, _ := cl.Cookie(session.CookieName)
			writeStore(t, a, func(ctx context.Context, tx *store.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE sessions SET two_factor_ok = 0`)
				return err
			})
			failCommits(t, a)
			send(t, a, cl).Status(500)
			var passed int
			if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT max(two_factor_ok) FROM sessions`).Scan(&passed); err != nil || passed != 0 {
				t.Errorf("the session is stored as past the challenge: %d, %v", passed, err)
			}
			if got, _ := cl.Cookie(session.CookieName); got != old {
				t.Error("the cookie changed")
			}
			if got := a.User(t, u.ID); got != u {
				t.Error("the user changed")
			}
			cl.Get(settingsPage).Status(200)
		})
	}
}

// The same for a sign-in: the guest keeps the session it had.
func TestSettings_AFailedSignInCommitKeepsTheGuestSession(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "sam@example.test", store.RoleMember)
	cl := a.Client(t)
	token := cl.Token()
	failCommits(t, a)
	// The guest's own first row is stored before the trap.
	loginPost(cl, "sam@example.test", "password").Status(500)
	if cl.Token() != token {
		t.Error("the guest session was replaced")
	}
}
