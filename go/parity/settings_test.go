package parity

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The member sections of the settings page (phase 9, written against PHP
// first): what each form changes in the database, which other sessions it
// ends and what the next page says. Setting up an authenticator has no case:
// the parity PHP app has the add-on only when its packages are installed.

const settingsPath = "/settings"

// settingsUser is a user signed in to a new browser.
func settingsUser(t *testing.T, app *harness.Instance) (int64, *harness.Client) {
	t.Helper()
	id := app.CreateUser(harness.User{Name: "Ana", Email: "ana@example.test", Password: "correct-horse"})
	backdate(t, app, id)
	c := app.NewClient(t)
	wantRedirect(t, c.Login("ana@example.test", "correct-horse"), "/")
	return id, c
}

// settingsForm sends a form of the settings page and returns the page it
// redirects back to.
func settingsForm(t *testing.T, c *harness.Client, method, action string, form url.Values) *harness.Response {
	t.Helper()
	r := c.Submit(settingsPath, method, action, form)
	wantRedirect(t, r, settingsPath)
	page := c.Follow(r)
	if page.Status != http.StatusOK {
		t.Fatalf("%s %s: the settings page answered %d", method, action, page.Status)
	}
	return page
}

func userColumn(app *harness.Instance, id int64, column string) string {
	return app.SQL(fmt.Sprintf("SELECT quote(%s) FROM users WHERE id = %d", column, id))
}

func addDevice(app *harness.Instance, id int64, hash string) {
	app.SQL(fmt.Sprintf(`INSERT INTO two_factor_remembered_devices (user_id, token_hash, expires_at, created_at, updated_at)
VALUES (%d, '%s', '2100-01-01 00:00:00', '2020-01-01 00:00:00', '2020-01-01 00:00:00')`, id, hash))
}

// wantKicked checks that a browser signed in before a revocation is logged
// out by its next request.
func wantKicked(t *testing.T, c *harness.Client) {
	t.Helper()
	r := c.Get(settingsPath)
	wantRedirect(t, r, "/login")
	wantText(t, c.Follow(r), msgAuthFailed)
}

func TestSettings_Account(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test"})
	id, c := settingsUser(t, app)
	form := func(name, email, current string) url.Values {
		return url.Values{"name": {name}, "email": {email}, "current_password": {current}}
	}

	before := snapshotUser(t, app, id)
	page := settingsForm(t, c, http.MethodPatch, "/settings/account", form("Ana Maria", "ana@example.test", ""))
	wantText(t, page, "Account updated.")
	after := snapshotUser(t, app, id)
	wantEffects(t, "a new name", before, after, fName, fUpdated)

	for _, refused := range []struct{ email, current, message string }{
		{"new@example.test", "", "Your current password is required to change your email address."},
		{"new@example.test", "wrong-horse", "That is not your current password."},
		{"bea@example.test", "correct-horse", "The email has already been taken."},
	} {
		page = settingsForm(t, c, http.MethodPatch, "/settings/account", form("Ana Maria", refused.email, refused.current))
		wantText(t, page, refused.message)
		wantNoText(t, page, "Account updated.")
		if !strings.Contains(page.Body, `value="`+refused.email+`"`) {
			t.Errorf("the refused form lost %s", refused.email)
		}
		wantEffects(t, "refused "+refused.message, after, snapshotUser(t, app, id))
	}

	backdate(t, app, id)
	before = snapshotUser(t, app, id)
	page = settingsForm(t, c, http.MethodPatch, "/settings/account", form("Ana Maria", "new@example.test", "correct-horse"))
	wantText(t, page, "Account updated.")
	wantEffects(t, "a new email", before, snapshotUser(t, app, id), fUpdated)
	if got := userColumn(app, id, "email"); got != "'new@example.test'" {
		t.Errorf("email %s", got)
	}
}

func TestSettings_PasswordChange(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id, c := settingsUser(t, app)
	other := app.NewClient(t)
	wantRedirect(t, other.Login("ana@example.test", "correct-horse"), "/")
	addDevice(app, id, "0000")
	form := url.Values{"current_password": {"correct-horse"}, "password": {"battery-staple"}, "password_confirmation": {"battery-staple"}}

	before := snapshotUser(t, app, id)
	wantText(t, settingsForm(t, c, http.MethodPatch, "/settings/password", form), "Password updated.")
	wantEffects(t, "password change", before, snapshotUser(t, app, id),
		fEpoch, fInvalidated, fToken, fPassword, fUpdated, fDevices)

	if got := c.Get(settingsPath).Status; got != http.StatusOK {
		t.Errorf("the session that changed it: %d", got)
	}
	wantKicked(t, other)
	fresh := app.NewClient(t)
	wantRedirect(t, fresh.Login("ana@example.test", "battery-staple"), "/")
}

func TestSettings_LogOutOtherDevices(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse",
		TwoFactor: "email", RecoveryCodes: []string{"AAAAA-BBBBB", "CCCCC-DDDDD"}})

	// This browser is signed in with a remember cookie and a remembered
	// device; another is signed in too.
	c := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, c, "ana@example.test", "correct-horse"), "/")
	wantRedirect(t, c.Submit(challengePath, http.MethodPost, challengePath,
		url.Values{"code": {"AAAAA-BBBBB"}, "recovery": {"1"}, "remember": {"1"}}), "/")
	other := app.NewClient(t)
	wantRedirect(t, other.Login("ana@example.test", "correct-horse"), "/")
	wantRedirect(t, other.Submit(challengePath, http.MethodPost, challengePath,
		url.Values{"code": {"CCCCC-DDDDD"}, "recovery": {"1"}}), "/")
	addDevice(app, id, "0000")
	backdate(t, app, id)

	before := snapshotUser(t, app, id)
	wantText(t, settingsForm(t, c, http.MethodPost, "/settings/log-out-other-devices", url.Values{"password": {"wrong-horse"}}),
		"That is not your current password.")
	wantEffects(t, "a wrong password", before, snapshotUser(t, app, id))

	wantText(t, settingsForm(t, c, http.MethodPost, "/settings/log-out-other-devices", url.Values{"password": {"correct-horse"}}),
		"Other devices have been logged out.")
	wantEffects(t, "log out other devices", before, snapshotUser(t, app, id),
		fEpoch, fInvalidated, fPassword, fUpdated, fDevices)
	if got := app.SQL(fmt.Sprintf("SELECT count(*) FROM two_factor_remembered_devices WHERE user_id = %d AND token_hash <> '0000'", id)); got != "1" {
		t.Errorf("%s of this device's rows left", got)
	}
	wantKicked(t, other)
	// This browser's remember cookie still signs it in.
	fresh := app.NewClient(t)
	wantRedirect(t, getWithCookie(t, app, fresh, "/login", rememberCookie(t, c)), "/")
}

var recoveryCodesRE = regexp.MustCompile(`(?s)<pre class="recovery-codes">(.*?)</pre>`)

func pageCodes(r *harness.Response) []string {
	m := recoveryCodesRE.FindStringSubmatch(r.Body)
	if m == nil {
		return nil
	}
	return strings.Fields(m[1])
}

func TestSettings_TwoFactorByEmail(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id, c := settingsUser(t, app)
	state := func() string {
		return app.SQL(fmt.Sprintf(`SELECT quote(two_factor_method), two_factor_confirmed_at IS NOT NULL,
two_factor_recovery_codes IS NOT NULL FROM users WHERE id = %d`, id))
	}
	password := url.Values{"password": {"correct-horse"}}

	page := settingsForm(t, c, http.MethodPost, "/settings/two-factor/enable",
		url.Values{"method": {"email"}, "password": {"wrong-horse"}})
	wantText(t, page, "The password is incorrect.")
	if got := state(); got != "NULL|0|0" {
		t.Fatalf("after a wrong password: %s", got)
	}

	page = settingsForm(t, c, http.MethodPost, "/settings/two-factor/enable",
		url.Values{"method": {"email"}, "password": {"correct-horse"}})
	wantText(t, page, "Two-factor authentication has been enabled.")
	wantText(t, page, "8 of 8 recovery")
	codes := pageCodes(page)
	if len(codes) != 8 {
		t.Fatalf("%d codes shown", len(codes))
	}
	if got := state(); got != "'email'|1|1" {
		t.Fatalf("after enabling: %s", got)
	}
	// Shown once, and this session is not sent to the challenge.
	if again := c.Get(settingsPath); again.Status != http.StatusOK || pageCodes(again) != nil {
		t.Fatalf("a reload: status %d, %d codes", again.Status, len(pageCodes(again)))
	}

	page = settingsForm(t, c, http.MethodPost, "/settings/two-factor/recovery-codes", password)
	wantText(t, page, "Recovery codes have been regenerated.")
	fresh := pageCodes(page)
	if len(fresh) != 8 || fresh[0] == codes[0] {
		t.Fatalf("after regenerating: %d codes", len(fresh))
	}

	page = settingsForm(t, c, http.MethodPost, "/settings/two-factor/disable", password)
	wantText(t, page, "Two-factor authentication has been disabled.")
	wantText(t, page, "Disabled")
	if got := state(); got != "NULL|0|0" {
		t.Errorf("after disabling: %s", got)
	}
}

// An array where a form takes text is refused with the field's message, and
// the page it goes back to renders (D44, D45).
func TestSettings_ArrayInput(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id, c := settingsUser(t, app)
	before := snapshotUser(t, app, id)
	const mustBeString = "The password field must be a string."
	for _, send := range []struct {
		method, action, message string
		form                    url.Values
	}{
		{http.MethodPatch, "/settings/account", "The name field must be a string.",
			url.Values{"name[]": {"a"}, "email": {"ana@example.test"}}},
		{http.MethodPatch, "/settings/account", "The email field must be a valid email address.",
			url.Values{"name": {"A"}, "email[]": {"a"}}},
		{http.MethodPatch, "/settings/account", "The current password field must be a string.",
			url.Values{"name": {"A"}, "email": {"new@example.test"}, "current_password[]": {"a"}}},
		{http.MethodPatch, "/settings/password", "The current password field must be a string.",
			url.Values{"current_password[]": {"a"}, "password": {"battery-staple"}, "password_confirmation": {"battery-staple"}}},
		{http.MethodPost, "/settings/log-out-other-devices", mustBeString, url.Values{"password[]": {"a"}}},
		{http.MethodPost, "/settings/two-factor/enable", mustBeString, url.Values{"method": {"email"}, "password[]": {"a"}}},
		{http.MethodPost, "/settings/two-factor/disable", mustBeString, url.Values{"password[]": {"a"}}},
		{http.MethodPost, "/settings/two-factor/recovery-codes", mustBeString, url.Values{"password[]": {"a"}}},
	} {
		wantText(t, settingsForm(t, c, send.method, send.action, send.form), send.message)
	}
	wantEffects(t, "array input", before, snapshotUser(t, app, id))
}
