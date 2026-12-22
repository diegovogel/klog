package web_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/Settings/SettingsHardeningTest.php.

func TestSettingsHardening_KeepsTheRecoveryCodeFormWhenTheCodeCannotBeMailed(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail, testkit.RecoveryCodes("AAAAA-BBBBB"))
	a.Mail().OnSend(func(mail.Message) error { return errors.New("SMTP outage") })
	cl := tfaPending(t, a, u)

	const text = "The code could not be sent. Use a recovery code, or try Resend code."
	page := cl.Get(tfaChallenge).Status(200).Contains(text).Contains(`id="toggle-recovery"`).Contains(`action="/two-factor/resend"`)
	if strings.Contains(page.Text(), "A verification code has been sent") {
		t.Error("the page also says a code was sent")
	}
	cl.Post("/two-factor/resend", nil).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); got != "The code could not be sent. Use a recovery code, or try again later." {
		t.Errorf("error %q", got)
	}
	if _, ok := cl.Session().Flashed("status"); ok {
		t.Error("a status is flashed beside the error")
	}
	if !strings.Contains(a.Logs(), "SMTP outage") {
		t.Error("the send failure is not logged")
	}
	cl.Post(tfaChallenge, url.Values{"code": {"aaaaa-bbbbb"}, "recovery": {"1"}}).RedirectsTo("/")
	tfaPassed(t, cl)
}

// Only a failed send is survived: a code that cannot be issued is a 500, as
// in PHP, whose try covers the send alone.
func TestTwoFactorChallenge_CodeThatCannotBeIssued(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `CREATE TRIGGER refuse BEFORE INSERT ON kv WHEN NEW.key LIKE 'two_factor_code:%'
BEGIN SELECT RAISE(FAIL, 'no code'); END`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cl.Get(tfaChallenge).Status(500)
	cl.Post("/two-factor/resend", nil).Status(500)
}

// enableAuthenticator is the password step of authenticator setup.
func enableAuthenticator(cl *testkit.Client) *testkit.Response {
	return cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}})
}

// confirmShown confirms with a code of the key the setup page shows.
func confirmShown(t *testing.T, a *testkit.App, cl *testkit.Client) *testkit.Response {
	t.Helper()
	code, err := auth.TOTPCode(shownKey(t, a, cl.Get(setupPage).Status(200).Text()), a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	return cl.Post(confirmPath, url.Values{"code": {code}})
}

func TestSettingsHardening_AuthenticatorSetup_AsksForThePasswordBeforeShowingOrConfirmingASecret(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	refused := func(res *testkit.Response) {
		t.Helper()
		res.RedirectsTo(settingsPage)
		if got := flashed(t, cl, "error"); got != "Enter your password again to set up an authenticator app." {
			t.Errorf("error %q", got)
		}
	}
	refused(cl.Get(setupPage))
	if _, ok := cl.Session().Get("pending_totp"); ok {
		t.Error("a secret was drawn without the password")
	}
	// A secret of the session, and a valid code of it, without the step.
	sess := cl.Session()
	sealed, err := a.Auth().SealForSession("session-pending-totp", sess.Binding(), []byte(testTOTPKey))
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Put("pending_totp", sealed); err != nil {
		t.Fatal(err)
	}
	commitSession(t, a, sess)
	code, err := auth.TOTPCode(testTOTPKey, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	refused(cl.Post(confirmPath, url.Values{"code": {code}}))
	if a.User(t, u.ID).TwoFactorMethod.Valid {
		t.Error("two-factor was enabled")
	}
}

func TestSettingsHardening_AuthenticatorSetup_StaysOpenForTenMinutesAfterThePassword(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	openSetup(t, a, cl, testTOTPKey)
	enableAuthenticator(cl).RedirectsTo(setupPage)

	a.Clock().Advance(10 * time.Minute)
	if shownKey(t, a, cl.Get(setupPage).Status(200).Text()) == testTOTPKey {
		t.Error("the password step kept the old secret")
	}
	a.Clock().Advance(time.Second)
	cl.Get(setupPage).RedirectsTo(settingsPage)
}

func TestSettingsHardening_AuthenticatorSetup_AsksForThePasswordAgainOnceConfirmed(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	enableAuthenticator(cl).RedirectsTo(setupPage)
	confirmShown(t, a, cl).RedirectsTo(settingsPage)
	if flashed(t, cl, "success") == "" {
		t.Fatal("not confirmed")
	}
	cl.Get(setupPage).RedirectsTo(settingsPage)
	if flashed(t, cl, "error") == "" {
		t.Error("no refusal")
	}
}

// A session that has not passed a challenge (two-factor was off) is not
// challenged on the page that shows the new codes.
func turnedOnClient(t *testing.T, a *testkit.App) *testkit.Client {
	t.Helper()
	u := a.CreateUser(t, "sam@example.test", store.RoleMember)
	cl := a.Client(t)
	cl.ActingAs(u, testkit.PendingTwoFactor())
	return cl
}

func codesShownOnSettings(t *testing.T, a *testkit.App, res *testkit.Response, cl *testkit.Client) {
	t.Helper()
	res.RedirectsTo(settingsPage)
	page := cl.Get(settingsPage).Status(200).Contains(savedCodesBox)
	if n := len(shownCodes(t, a, page.Text())); n != 8 {
		t.Errorf("%d codes shown", n)
	}
}

func TestSettingsHardening_TurningOnTwoFactor_ShowsTheRecoveryCodesAfterEnablingEmailCodes(t *testing.T) {
	a := testkit.New(t)
	cl := turnedOnClient(t, a)
	res := cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}})
	codesShownOnSettings(t, a, res, cl)
}

func TestSettingsHardening_TurningOnTwoFactor_ShowsTheRecoveryCodesAfterConfirmingAnAuthenticator(t *testing.T) {
	a := testkit.New(t)
	cl := turnedOnClient(t, a)
	enableAuthenticator(cl).RedirectsTo(setupPage)
	codesShownOnSettings(t, a, confirmShown(t, a, cl), cl)
}

// newSessionID runs step on a signed-in client and checks that the session
// moved: the old cookie is signed in nowhere, the new one is, and the CSRF
// token is the same.
func newSessionID(t *testing.T, step func(t *testing.T, cl *testkit.Client)) {
	t.Helper()
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	old, _ := cl.Cookie(session.CookieName)
	token := cl.Session().Token()
	step(t, cl)
	if now, _ := cl.Cookie(session.CookieName); now == old {
		t.Fatal("the session id did not change")
	}
	cl.Get(settingsPage).Status(200)
	if cl.Session().Token() != token {
		t.Error("the CSRF token changed")
	}
	copied := a.Client(t)
	copied.SetCookie(session.CookieName, old)
	copied.Get(settingsPage).RedirectsTo("/login")
}

func succeeded(t *testing.T, cl *testkit.Client, res *testkit.Response) {
	t.Helper()
	res.RedirectsTo(settingsPage)
	if flashed(t, cl, "success") == "" {
		t.Fatal("the step did not succeed")
	}
}

func TestSettingsHardening_ANewSessionId_FollowsAPasswordChange(t *testing.T) {
	newSessionID(t, func(t *testing.T, cl *testkit.Client) {
		succeeded(t, cl, cl.Patch(passwordPath, passwordForm("password", "new-password")))
	})
}

func TestSettingsHardening_ANewSessionId_FollowsLoggingOutOtherDevices(t *testing.T) {
	newSessionID(t, func(t *testing.T, cl *testkit.Client) {
		succeeded(t, cl, cl.Post(logOutPath, url.Values{"password": {"password"}}))
	})
}

func TestSettingsHardening_ANewSessionId_FollowsThePasswordStepOfAuthenticatorSetup(t *testing.T) {
	newSessionID(t, func(t *testing.T, cl *testkit.Client) {
		enableAuthenticator(cl).RedirectsTo(setupPage)
		if _, ok := cl.Session().Get("totp_authorized_at"); !ok {
			t.Error("the setup is not open")
		}
	})
}

func TestSettingsHardening_ANewSessionId_FollowsRegeneratingTheRecoveryCodes(t *testing.T) {
	newSessionID(t, func(t *testing.T, cl *testkit.Client) {
		succeeded(t, cl, cl.Post(codesPath, url.Values{"password": {"password"}}))
	})
}

func TestSettingsHardening_ANewSessionId_FollowsTurningOnTwoFactor(t *testing.T) {
	newSessionID(t, func(t *testing.T, cl *testkit.Client) {
		succeeded(t, cl, cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}}))
	})
}

func TestSettingsHardening_AnswersAnArrayWhereAPasswordBelongsWithAValidationMessage(t *testing.T) {
	array := []string{"x"}
	for name, c := range map[string]struct {
		method, path string
		form         url.Values
		bag, field   string
	}{
		"account": {"PATCH", accountPath, url.Values{"name": {"A"}, "email": {"new@example.com"}, "current_password[]": array}, "account", "current_password"},
		"password": {"PATCH", passwordPath, url.Values{"current_password[]": array, "password": {"new-password"}, "password_confirmation": {"new-password"}},
			"password", "current_password"},
		"log out others": {"POST", logOutPath, url.Values{"password[]": array}, "logout_others", "password"},
		"enable":         {"POST", enablePath, url.Values{"method": {"email"}, "password[]": array}, "default", "password"},
		"disable":        {"POST", disablePath, url.Values{"password[]": array}, "default", "password"},
		"recovery codes": {"POST", codesPath, url.Values{"password[]": array}, "regenerate", "password"},
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			u, cl := settingsClient(t, a)
			var res *testkit.Response
			if c.method == "PATCH" {
				res = cl.Patch(c.path, c.form)
			} else {
				res = cl.Post(c.path, c.form)
			}
			res.Status(302)
			want := "The " + strings.ReplaceAll(c.field, "_", " ") + " field must be a string."
			if got := cl.Session().Errors(c.bag).First(c.field); got != want {
				t.Errorf("error %q, want %q", got, want)
			}
			if got := a.User(t, u.ID); got != u {
				t.Error("the user row changed")
			}
		})
	}
}

// refuseWrites makes every statement on ("UPDATE ON users") fail with why.
func refuseWrites(t *testing.T, a *testkit.App, on, why string) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), "CREATE TRIGGER refuse BEFORE "+on+" BEGIN SELECT RAISE(ABORT, '"+why+"'); END")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSettingsHardening_RendersTheSettingsPageWhenOldInputIsAnArray(t *testing.T) {
	array := []string{"a"}
	for name, c := range map[string]struct {
		method, path string
		form         url.Values
	}{
		"account name":     {"PATCH", accountPath, url.Values{"name[]": array, "email": {"a@example.com"}}},
		"account email":    {"PATCH", accountPath, url.Values{"name": {"A"}, "email[]": array}},
		"invite name":      {"POST", invitePath, url.Values{"name[]": array, "email": {"b@example.com"}, "role": {"member"}}},
		"invite email":     {"POST", invitePath, url.Values{"name": {"B"}, "email[]": array, "role": {"member"}}},
		"maintainer email": {"PATCH", maintainerPath, url.Values{"maintainer_email[]": array}},
		"remember days":    {"PATCH", daysPath, url.Values{"remember_days[]": {"5"}}},
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			_, cl := adminClient(t, a)
			send := cl.Post
			if c.method == "PATCH" {
				send = cl.Patch
			}
			send(c.path, c.form, "Referer", "http://localhost/settings").RedirectsTo(settingsPage)
			if cl.Session().Errors("default").Empty() && cl.Session().Errors("account").Empty() &&
				cl.Session().Errors("invite").Empty() {
				t.Fatal("the form was not refused")
			}
			cl.Get(settingsPage).Status(200).Contains("Existing users").Contains("</html>")
		})
	}
}

func TestSettingsHardening_ReportsAFailedRoleChangeOrDeactivationAndShowsAFixedText(t *testing.T) {
	for _, c := range []struct {
		name, method, action, key, text string
		form                            url.Values
	}{
		{"role", "PATCH", "role", "role", "Could not change the role. Try again.", url.Values{"role": {"admin"}}},
		{"deactivate", "POST", "deactivate", "deactivate", "Could not deactivate the user. Try again.", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			_, cl := adminClient(t, a)
			other := a.CreateUser(t, "other@example.com", store.RoleMember)
			refuseWrites(t, a, "UPDATE ON users", "secret detail")
			send := cl.Post
			if c.method == "PATCH" {
				send = cl.Patch
			}
			send(userPath(other, c.action), c.form).RedirectsTo(settingsPage)
			if got := pageError(cl, "default", c.key); got != c.text {
				t.Errorf("error %q", got)
			}
			if !strings.Contains(a.Logs(), "secret detail") {
				t.Error("the failure is not logged")
			}
			page := cl.Get(settingsPage).Status(200).Contains(c.text).Text()
			if strings.Contains(page, "secret detail") {
				t.Error("the page shows the failure's message")
			}
			if got := a.User(t, other.ID); got != other {
				t.Error("the user row changed")
			}
		})
	}
}

// resendRefused runs meanwhile while the resend's mail is being sent, so
// the check inside the Write is the one that has to answer.
func resendRefused(t *testing.T, meanwhile func(a *testkit.App, userID int64) error, text string) {
	t.Helper()
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "n@example.com", store.RoleMember)
	old := a.CreateInvite(t, u.ID)
	a.Mail().OnSend(func(mail.Message) error { return meanwhile(a, u.ID) })
	cl.Post(userPath(u, "resend-invite"), nil).RedirectsTo(settingsPage)
	if got := pageError(cl, "default", "invite"); got != text {
		t.Errorf("error %q", got)
	}
	if got, ok := invite(t, a, u.ID); !ok || got.Token != old.Token {
		t.Error("the invite was replaced")
	}
}

func TestSettingsHardening_RefusesAResendWhenTheInviteWasAcceptedAfterTheUserWasLoaded(t *testing.T) {
	resendRefused(t, func(a *testkit.App, userID int64) error {
		return a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), "UPDATE user_invites SET accepted_at = ? WHERE user_id = ?",
				store.FormatTime(a.Clock().Now()), userID)
			return err
		})
	}, "User has already accepted their invite.")
}

func TestSettingsHardening_RefusesAResendWhenTheUserWasDeactivatedAfterBeingLoaded(t *testing.T) {
	resendRefused(t, func(a *testkit.App, userID int64) error {
		return a.Auth().Deactivate(context.Background(), userID)
	}, resendRefusal)
}
