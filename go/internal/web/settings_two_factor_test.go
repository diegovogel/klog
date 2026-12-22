package web_test

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/TwoFactorSettingsTest.php. Its two cases of an
// installation without the authenticator add-on have no twin: the Go app
// always has it (planned difference 1).

func TestTwoFactorSettings_SettingsPage_ShowsTheSettingsPageWithTwoFactorSection(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Get(settingsPage).Status(200).Contains("Settings").Contains("Two-Factor Authentication")
}

func TestTwoFactorSettings_SettingsPage_ShowsStatusAsDisabledWhen2faIsOff(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Get(settingsPage).Status(200).Contains("Disabled").Contains(`value="email"`).Contains(`value="authenticator"`)
}

func TestTwoFactorSettings_SettingsPage_ShowsStatusAsEnabledWhen2faIsOn(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a, testkit.TwoFactor(store.TwoFactorEmail))
	cl.Get(settingsPage).Status(200).Contains("Enabled").Contains("8 of 8 recovery")
}

func TestTwoFactorSettings_Enable_EnablesEmailTwoFactorWithValidPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}}).RedirectsTo(settingsPage)
	if got := flashed(t, cl, "success"); got != "Two-factor authentication has been enabled." {
		t.Errorf("success %q", got)
	}
	if n := len(shownCodes(t, a, cl.Get(settingsPage).Status(200).Text())); n != 8 {
		t.Errorf("%d codes shown", n)
	}
	got := a.User(t, u.ID)
	if got.TwoFactorMethod.V != string(store.TwoFactorEmail) || !got.TwoFactorConfirmedAt.Valid {
		t.Errorf("method %q, confirmed %v", got.TwoFactorMethod.V, got.TwoFactorConfirmedAt.Valid)
	}
}

func TestTwoFactorSettings_Enable_RejectsEnableWithWrongPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"wrong-password"}}).SessionHasErrors("default", "password")
	if a.User(t, u.ID).TwoFactorMethod.Valid {
		t.Error("two-factor was enabled")
	}
}

func TestTwoFactorSettings_Enable_RejectsEnableWithInvalidMethod(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"invalid"}, "password": {"password"}}).SessionHasErrors("default", "method")
	if a.User(t, u.ID).TwoFactorMethod.Valid {
		t.Error("two-factor was enabled")
	}
}

func TestTwoFactorSettings_Enable_RedirectsToAuthenticatorSetupWhenChoosingAuthenticator(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}).RedirectsTo(setupPage)
	cl.Get(setupPage).Status(200).Contains("Set Up Authenticator App")
	if a.User(t, u.ID).TwoFactorMethod.Valid {
		t.Error("two-factor was enabled before the code")
	}
}

func TestTwoFactorSettings_Disable_DisablesTwoFactorWithValidPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a, testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes("AAAAA-BBBBB"))
	res := cl.Post(disablePath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if ck, ok := res.Cookie(auth.DeviceCookie); !ok || ck.MaxAge >= 0 {
		t.Error("the remembered-device cookie was not forgotten")
	}
	if got := flashed(t, cl, "success"); got != "Two-factor authentication has been disabled." {
		t.Errorf("success %q", got)
	}
	got := a.User(t, u.ID)
	if got.TwoFactorMethod.Valid || got.TwoFactorConfirmedAt.Valid || got.TwoFactorRecoveryCodes.Valid {
		t.Errorf("two-factor is still set: %q", got.TwoFactorMethod.V)
	}
}

func TestTwoFactorSettings_Disable_RejectsDisableWithWrongPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a, testkit.TwoFactor(store.TwoFactorEmail))
	cl.Post(disablePath, url.Values{"password": {"wrong-password"}}).SessionHasErrors("default", "password")
	if a.User(t, u.ID).TwoFactorMethod.V != string(store.TwoFactorEmail) {
		t.Error("two-factor was disabled")
	}
}

func TestTwoFactorSettings_RegenerateRecoveryCodes_RegeneratesRecoveryCodesWithValidPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a, testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes("AAAAA-BBBBB"))
	cl.Post(codesPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	if got := flashed(t, cl, "success"); got != "Recovery codes have been regenerated." {
		t.Errorf("success %q", got)
	}
	codes := shownCodes(t, a, cl.Get(settingsPage).Status(200).Contains("8 of 8 recovery").Text())
	if len(codes) != 8 {
		t.Fatalf("%d codes shown", len(codes))
	}
	if ok, err := a.Auth().SpendRecoveryCode(context.Background(), a.User(t, u.ID), codes[0]); !ok || err != nil {
		t.Errorf("a shown code: %v, %v", ok, err)
	}
}

func TestTwoFactorSettings_RegenerateRecoveryCodes_RejectsRegenerationWithWrongPassword(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a, testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes("AAAAA-BBBBB"))
	cl.Post(codesPath, url.Values{"password": {"wrong-password"}}).SessionHasErrors("regenerate", "password")
	// Under the field it was typed into, not under the disable form's.
	above, below, _ := strings.Cut(cl.Get(settingsPage).Text(), `id="regen-password"`)
	if !strings.Contains(below, "The password is incorrect.") || strings.Contains(above, "The password is incorrect.") {
		t.Error("the message is not under the regenerate field")
	}
	if a.User(t, u.ID).TwoFactorRecoveryCodes != u.TwoFactorRecoveryCodes {
		t.Error("the codes changed")
	}
}

const codeRefusal = "The provided code is invalid. Please try again."

func TestTwoFactorSettings_AuthenticatorConfirmation_RejectsConfirmationWithoutASessionSecret(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	openSetup(t, a, cl, "")
	cl.Post(confirmPath, url.Values{"code": {"123456"}}).SessionHasErrors("default", "code")
	if a.User(t, u.ID).TwoFactorMethod.Valid {
		t.Error("two-factor was enabled")
	}
}

func TestTwoFactorSettings_AuthenticatorConfirmation_RejectsConfirmationWithWrongCode(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	openSetup(t, a, cl, testTOTPKey)
	wrong := "000000"
	if auth.TOTPVerify(testTOTPKey, wrong, a.Clock().Now()) {
		wrong = "000001"
	}
	cl.Post(confirmPath, url.Values{"code": {wrong}}).SessionHasErrors("default", "code")
	if got := cl.Session().Errors("default").First("code"); got != codeRefusal {
		t.Errorf("error %q", got)
	}
	if a.User(t, u.ID).TwoFactorMethod.Valid {
		t.Error("two-factor was enabled")
	}
}

func TestTwoFactorSettings_AuthenticatorConfirmation_ConfirmsAuthenticatorWithValidCode(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	openSetup(t, a, cl, testTOTPKey)
	code, err := auth.TOTPCode(testTOTPKey, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	cl.Post(confirmPath, url.Values{"code": {code}}).RedirectsTo(settingsPage)
	if got := flashed(t, cl, "success"); got != "Authenticator app has been configured." {
		t.Errorf("success %q", got)
	}
	if n := len(shownCodes(t, a, cl.Get(settingsPage).Status(200).Contains("Authenticator app").Text())); n != 8 {
		t.Errorf("%d codes shown", n)
	}
	got := a.User(t, u.ID)
	if got.TwoFactorMethod.V != string(store.TwoFactorAuthenticator) || !got.TwoFactorConfirmedAt.Valid {
		t.Errorf("method %q, confirmed %v", got.TwoFactorMethod.V, got.TwoFactorConfirmedAt.Valid)
	}
	// The stored secret is the one the page showed: its codes verify.
	a.Clock().Advance(30 * time.Second)
	next, err := auth.TOTPCode(testTOTPKey, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := a.Auth().Verify(context.Background(), got, next); !ok || err != nil {
		t.Errorf("a code of the confirmed secret: %v, %v", ok, err)
	}
}

// The QR code on the setup page is the otpauth URI of the key shown under it.
// internal/auth reads QRMatrix's symbols back.
func TestAuthenticatorSetup_PageQRReadsAsTheURI(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	openSetup(t, a, cl, "")
	body := cl.Get(setupPage).Status(200).Text()
	secret := shownKey(t, a, body)
	want, err := auth.QRMatrix(auth.TOTPURI("Klog", u.Email, secret))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(body, `<path fill="#000" d="`)
	d, _, ok2 := strings.Cut(rest, `"`)
	if !ok || !ok2 {
		t.Fatal("no QR path on the page")
	}
	got := make([][]bool, len(want))
	for i := range got {
		got[i] = make([]bool, len(want))
	}
	for _, run := range strings.Split(strings.TrimSuffix(d, "z"), "z") {
		var x, y, n, back int
		if _, err := fmt.Sscanf(run, "M%d %dh%dv1h-%d", &x, &y, &n, &back); err != nil || n != back {
			t.Fatalf("path segment %q: %v", run, err)
		}
		for i := range n {
			got[y-4][x-4+i] = true
		}
	}
	for y := range want {
		if !slices.Equal(got[y], want[y]) {
			t.Fatalf("row %d of the drawn code differs", y)
		}
	}
}

// Every page load shows one secret until the password step is repeated, which
// draws a new one.
func TestAuthenticatorSetup_ASecretLastsUntilThePasswordIsAskedAgain(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	step := func() {
		cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}).RedirectsTo(setupPage)
	}
	step()
	first := shownKey(t, a, cl.Get(setupPage).Status(200).Text())
	if again := shownKey(t, a, cl.Get(setupPage).Status(200).Text()); again != first {
		t.Error("a reload shows another secret")
	}
	step()
	if shownKey(t, a, cl.Get(setupPage).Status(200).Text()) == first {
		t.Error("a second password step kept the secret")
	}
}

// The session table holds no recovery code and no pending secret in plain
// text, and the codes are shown on one page only.
func TestSettings_RecoveryCodesAreSealedAndShownOnce(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}}).RedirectsTo(settingsPage)
	stored := sessionData(t, a)
	codes := shownCodes(t, a, cl.Get(settingsPage).Status(200).Text())
	if len(codes) != 8 {
		t.Fatalf("%d codes shown", len(codes))
	}
	for _, c := range codes {
		if strings.Contains(stored, c) {
			t.Fatal("the session row holds a recovery code")
		}
	}
	cl.Get(settingsPage).Status(200)
	if body := cl.Get(settingsPage).Text(); strings.Contains(body, savedCodesBox) || strings.Contains(body, codes[0]) {
		t.Error("the codes are shown again")
	}
}

func TestSettings_PendingSecretIsSealed(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}).RedirectsTo(setupPage)
	secret := shownKey(t, a, cl.Get(setupPage).Status(200).Text())
	if strings.Contains(sessionData(t, a), secret) {
		t.Fatal("the session row holds the secret")
	}
	// Sealed for another session, it is not taken over.
	sealed, err := a.Auth().SealForSession("session-pending-totp", "0000", []byte(testTOTPKey))
	if err != nil {
		t.Fatal(err)
	}
	sess := cl.Session()
	if err := sess.Put("pending_totp", sealed); err != nil {
		t.Fatal(err)
	}
	commitSession(t, a, sess)
	if got := shownKey(t, a, cl.Get(setupPage).Status(200).Text()); got == testTOTPKey {
		t.Error("a secret of another session is shown")
	}
}

// sessionData is every session's data column, as stored.
func sessionData(t *testing.T, a *testkit.App) string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), `SELECT data FROM sessions`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var d []byte
		if err := rows.Scan(&d); err != nil {
			t.Fatal(err)
		}
		out.Write(d)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		t.Fatal("no session data read")
	}
	return out.String()
}

// The pending secret lives through the steps that give the session a new id,
// as PHP's session data does.
func TestSettings_PendingSecretSurvivesANewSessionID(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}).RedirectsTo(setupPage)
	secret := shownKey(t, a, cl.Get(setupPage).Status(200).Text())
	old, _ := cl.Cookie(session.CookieName)
	cl.Post(logOutPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	cl.Post(codesPath, url.Values{"password": {"password"}}).RedirectsTo(settingsPage)
	cl.Patch(passwordPath, passwordForm("password", "new-password")).RedirectsTo(settingsPage)
	if now, _ := cl.Cookie(session.CookieName); now == old {
		t.Fatal("the session id did not change")
	}
	if got := shownKey(t, a, cl.Get(setupPage).Status(200).Text()); got != secret {
		t.Error("the pending secret was lost or replaced")
	}
}

// Demo mode refuses every write of the settings page.
func TestDemoMode_BlockInDemoGuardrail_BlocksEverySettingsMutationInDemoMode(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	u, cl := adminClient(t, a)
	other := a.CreateUser(t, "other@example.com", store.RoleMember)
	old := a.CreateInvite(t, other.ID)
	gone := a.CreateUser(t, "gone@example.com", store.RoleMember, testkit.Deactivated())
	for _, c := range []struct {
		method, path string
		form         url.Values
	}{
		{"PATCH", accountPath, url.Values{"name": {"X"}, "email": {u.Email}}},
		{"PATCH", passwordPath, passwordForm("password", "new-password")},
		{"POST", logOutPath, url.Values{"password": {"password"}}},
		{"POST", enablePath, url.Values{"method": {"email"}, "password": {"password"}}},
		{"POST", disablePath, url.Values{"password": {"password"}}},
		{"POST", codesPath, url.Values{"password": {"password"}}},
		{"POST", confirmPath, url.Values{"code": {"123456"}}},
		{"PATCH", maintainerPath, url.Values{"maintainer_email": {"x@example.com"}}},
		{"PATCH", daysPath, url.Values{"remember_days": {"7"}}},
		{"PATCH", screenshotsPath, url.Values{"enabled": {"0"}}},
		{"POST", installPath, nil},
		{"POST", invitePath, newInvite("New", "new@example.com", store.RoleMember)},
		{"POST", userPath(other, "resend-invite"), nil},
		{"PATCH", userPath(other, "role"), roleForm(store.RoleAdmin)},
		{"POST", userPath(other, "deactivate"), nil},
		{"POST", userPath(gone, "reactivate"), nil},
	} {
		if c.method == "PATCH" {
			cl.Patch(c.path, c.form, "Referer", "http://localhost/settings").RedirectsTo(settingsPage)
		} else {
			cl.Post(c.path, c.form, "Referer", "http://localhost/settings").RedirectsTo(settingsPage)
		}
		if got := flashed(t, cl, "error"); got != "This action is disabled in the demo." {
			t.Errorf("%s: error %q", c.path, got)
		}
	}
	for _, want := range []store.User{u, other, gone} {
		if got := a.User(t, want.ID); got != want {
			t.Errorf("the row of user %d changed", want.ID)
		}
	}
	if got, ok := invite(t, a, other.ID); !ok || got != old {
		t.Error("the invite changed")
	}
	if _, ok := userByEmail(t, a, "new@example.com"); ok || len(a.Mail().Sent()) != 0 || len(checkJobs(t, a)) != 0 {
		t.Error("a user, a mail or a job was made")
	}
	for _, key := range []string{"maintainer_email", "two_factor_remember_days", "screenshots_enabled"} {
		if _, ok := setting(t, a, key); ok {
			t.Errorf("%s was stored", key)
		}
	}
}

// Route model binding runs before the gates, as in PHP: an unknown user is a
// 404 even to someone who may not act on users.
func TestSettings_UnknownUserIsA404BeforeTheGates(t *testing.T) {
	a := testkit.New(t)
	target := a.CreateUser(t, "other@example.com", store.RoleMember)
	_, member := settingsClient(t, a)
	member.Post("/settings/users/999/deactivate", nil).Status(404)
	member.Post(userPath(target, "deactivate"), nil).Status(403)

	pending := a.Client(t)
	pending.ActingAs(a.CreateUser(t, "tfa@example.com", store.RoleAdmin, testkit.TwoFactor(store.TwoFactorEmail)),
		testkit.PendingTwoFactor())
	pending.Post("/settings/users/999/deactivate", nil).Status(404)
	pending.Post(userPath(target, "deactivate"), nil).RedirectsTo("/two-factor/challenge")
	if a.User(t, target.ID).DeactivatedAt.Valid {
		t.Error("the user was deactivated")
	}
}

// The authenticator's password step is what opens secret setup: a wrong
// password opens nothing.
func TestSettings_AuthenticatorStepRefusesAWrongPassword(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	old, _ := cl.Cookie(session.CookieName)
	cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"wrong"}}).SessionHasErrors("default", "password")
	if _, ok := cl.Session().Get("totp_authorized_at"); ok {
		t.Error("the step is authorized")
	}
	if got, _ := cl.Cookie(session.CookieName); got != old {
		t.Error("the session id changed")
	}
	cl.Get(setupPage).RedirectsTo(settingsPage)
}

func TestSettings_PendingSecretSurvivesEnablingEmailCodes(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}).RedirectsTo(setupPage)
	secret := shownKey(t, a, cl.Get(setupPage).Status(200).Text())
	cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}}).RedirectsTo(settingsPage)
	if got := shownKey(t, a, cl.Get(setupPage).Status(200).Text()); got != secret {
		t.Error("the pending secret was lost or replaced")
	}
}

// A code of the wrong length is refused by the rule, before it is checked.
func TestSettings_AuthenticatorCodeIsSixCharacters(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	openSetup(t, a, cl, testTOTPKey)
	cl.Post(confirmPath, url.Values{"code": {"12345"}})
	if got := cl.Session().Errors("default").First("code"); got != "The code field must be 6 characters." {
		t.Errorf("error %q", got)
	}
}

func TestTwoFactorSettings_PasswordManagersAndHistory_OffersTheCurrentPasswordToEveryTwoFactorPasswordField(t *testing.T) {
	a := testkit.New(t)
	u, cl := settingsClient(t, a)
	wantField := func(body, id string) {
		t.Helper()
		if !regexp.MustCompile(`<input id="` + id + `"[^>]* autocomplete="current-password"`).MatchString(body) {
			t.Errorf("%s is not marked as the current password", id)
		}
	}
	wantField(cl.Get(settingsPage).Status(200).Text(), "enable-password")

	if _, err := a.Auth().EnableTwoFactor(context.Background(), u.ID, store.TwoFactorEmail, "", nil); err != nil {
		t.Fatal(err)
	}
	enabled := cl.Get(settingsPage).Status(200).Text()
	wantField(enabled, "disable-password")
	wantField(enabled, "regen-password")
}

func TestTwoFactorSettings_PasswordManagersAndHistory_KeepsAPageThatShowsRecoveryCodesOutOfTheBrowserCache(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	if got := cl.Get(settingsPage).Status(200).Header.Get("Cache-Control"); got != "no-cache, private" {
		t.Errorf("Cache-Control %q", got)
	}

	cl.Post(enablePath, url.Values{"method": {"email"}, "password": {"password"}}).RedirectsTo(settingsPage)
	page := cl.Get(settingsPage).Status(200)
	if len(shownCodes(t, a, page.Text())) == 0 {
		t.Fatal("no codes on the page")
	}
	if got := page.Header.Get("Cache-Control"); got != "no-store, private" {
		t.Errorf("Cache-Control %q", got)
	}
}

func TestTwoFactorSettings_PasswordManagersAndHistory_KeepsTheAuthenticatorSetupPageOutOfTheBrowserCache(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Post(enablePath, url.Values{"method": {"authenticator"}, "password": {"password"}}).RedirectsTo(setupPage)

	page := cl.Get(setupPage).Status(200)
	shownKey(t, a, page.Text())
	if got := page.Header.Get("Cache-Control"); got != "no-store, private" {
		t.Errorf("Cache-Control %q", got)
	}
}
