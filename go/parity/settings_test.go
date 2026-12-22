package parity

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The settings page (phase 9, written against PHP first): what each form
// changes in the database, which other sessions it ends and what the next page
// says. Setting up an authenticator has no case: the parity PHP app has the
// add-on only when its packages are installed.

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
		// A change of the letter case alone is a change.
		{"ANA@example.test", "", "Your current password is required to change your email address."},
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

	// A number in a JSON body comes back in the field as PHP casts it.
	for sent, shown := range map[string]string{"1e2": "100", "1.0": "1", "3.6e1": "36", "-0.0": "-0"} {
		body := fmt.Sprintf(`{"_method":"PATCH","_token":%q,"name":%s,"email":"new@example.test"}`, c.Token(settingsPath), sent)
		req, err := http.NewRequest(http.MethodPost, app.BaseURL+"/settings/account", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Referer", app.BaseURL+settingsPath)
		r := c.Do(req)
		wantRedirect(t, r, settingsPath)
		wantValue(t, c.Follow(r), shown)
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
	} {
		wantText(t, settingsForm(t, c, send.method, send.action, send.form), send.message)
	}
	wantEffects(t, "array input", before, snapshotUser(t, app, id))
	// This one's message is under the regenerate field, which only an account
	// with two-factor on has.
	settingsForm(t, c, http.MethodPost, "/settings/two-factor/enable", url.Values{"method": {"email"}, "password": {"correct-horse"}})
	before = snapshotUser(t, app, id)
	wantText(t, settingsForm(t, c, http.MethodPost, "/settings/two-factor/recovery-codes", url.Values{"password[]": {"a"}}), mustBeString)
	wantEffects(t, "array input with two-factor on", before, snapshotUser(t, app, id))
}

// settingsAdmin is an admin signed in to a new browser.
func settingsAdmin(t *testing.T, app *harness.Instance) (int64, *harness.Client) {
	t.Helper()
	id := app.CreateUser(harness.User{Name: "Ada", Email: "ada@example.test", Password: "correct-horse", Role: "admin"})
	backdate(t, app, id)
	c := app.NewClient(t)
	wantRedirect(t, c.Login("ada@example.test", "correct-horse"), "/")
	return id, c
}

func appSetting(app *harness.Instance, key string) string {
	return app.SQL(fmt.Sprintf("SELECT quote(value) FROM app_settings WHERE key = '%s'", key))
}

func wantSetting(t *testing.T, app *harness.Instance, key, want string) {
	t.Helper()
	if got := appSetting(app, key); got != want {
		t.Errorf("%s is %s, want %s", key, got, want)
	}
}

func wantValue(t *testing.T, r *harness.Response, value string) {
	t.Helper()
	if !strings.Contains(r.Body, `value="`+value+`"`) {
		t.Errorf("no field holds %q", value)
	}
}

func TestSettings_MaintainerAndRememberDays(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	_, c := settingsAdmin(t, app)
	email := func(v string) *harness.Response {
		return settingsForm(t, c, http.MethodPatch, "/settings/maintainer-email", url.Values{"maintainer_email": {v}})
	}
	days := func(v string) *harness.Response {
		return settingsForm(t, c, http.MethodPatch, "/settings/two-factor-expiration", url.Values{"remember_days": {v}})
	}

	page := email("ops@example.test")
	wantText(t, page, "Maintainer email updated.")
	wantValue(t, page, "ops@example.test")
	wantSetting(t, app, "maintainer_email", "'ops@example.test'")

	page = email("not-an-email")
	wantText(t, page, "The maintainer email field must be a valid email address.")
	wantValue(t, page, "not-an-email")
	wantSetting(t, app, "maintainer_email", "'ops@example.test'")

	// Blank is NULL, which leaves MAINTAINER_EMAIL in charge.
	page = email("")
	wantText(t, page, "Maintainer email updated.")
	wantValue(t, page, harness.MaintainerEmail)
	wantSetting(t, app, "maintainer_email", "NULL")

	page = days("7")
	wantText(t, page, "Two-factor expiration updated.")
	wantValue(t, page, "7")
	wantSetting(t, app, "two_factor_remember_days", "'7'")
	for value, message := range map[string]string{
		"0":    "The remember days field must be at least 1.",
		"1000": "The remember days field must not be greater than 365.",
		"abc":  "The remember days field must be an integer.",
		"":     "The remember days field is required.",
	} {
		page = days(value)
		wantText(t, page, message)
		wantNoText(t, page, "Two-factor expiration updated.")
	}
	wantSetting(t, app, "two_factor_remember_days", "'7'")
}

const inviteSubject = "You've been invited to Klog"

var inviteLinkRE = regexp.MustCompile(`/invites/([A-Za-z0-9]{64})`)

// mailedInvite checks the newest mail to rcpt links the user's invite.
func mailedInvite(t *testing.T, app *harness.Instance, rcpt string) (token string) {
	t.Helper()
	msg, ok := app.Mail.WaitFor(rcpt, 5*time.Second)
	if !ok {
		t.Fatalf("no mail to %s", rcpt)
	}
	if msg.Subject != inviteSubject {
		t.Errorf("subject %q", msg.Subject)
	}
	token = app.SQL(fmt.Sprintf(
		"SELECT token FROM user_invites JOIN users ON users.id = user_invites.user_id WHERE users.email = '%s'", rcpt))
	m := inviteLinkRE.FindStringSubmatch(msg.Body)
	if m == nil || m[1] != token {
		t.Errorf("the mail to %s does not link its invite", rcpt)
	}
	return token
}

func TestSettings_Invite(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	_, c := settingsAdmin(t, app)
	send := func(name, email, role string) *harness.Response {
		return settingsForm(t, c, http.MethodPost, "/settings/users/invite",
			url.Values{"name": {name}, "email": {email}, "role": {role}})
	}
	resend := func(id int64) *harness.Response {
		return settingsForm(t, c, http.MethodPost, fmt.Sprintf("/settings/users/%d/resend-invite", id), url.Values{})
	}

	wantText(t, send("Newbie", "new@example.test", "member"), "Invitation sent.")
	row := app.SQL(`SELECT users.id, name, role, user_invites.accepted_at IS NULL, user_invites.expires_at > user_invites.created_at
FROM users JOIN user_invites ON users.id = user_invites.user_id WHERE email = 'new@example.test'`)
	var id int64
	if _, err := fmt.Sscan(row, &id); err != nil || row != fmt.Sprintf("%d|Newbie|member|1|1", id) {
		t.Fatalf("invited row %q", row)
	}
	first := mailedInvite(t, app, "new@example.test")

	wantText(t, resend(id), "Invitation resent.")
	if second := mailedInvite(t, app, "new@example.test"); second == first {
		t.Error("the token was not replaced")
	}

	mails := app.Mail.Count()
	page := send("Twice", "new@example.test", "admin")
	wantText(t, page, "The email has already been taken.")
	wantValue(t, page, "Twice")
	if !strings.Contains(page.Body, `<option value="admin" selected`) {
		t.Error("the refused form lost the role")
	}

	never := app.CreateUser(harness.User{Email: "never@example.test"})
	wantText(t, resend(never), "This user was not invited; cannot resend an invite.")
	app.SQL(fmt.Sprintf("UPDATE users SET deactivated_at = '2020-01-01 00:00:00' WHERE id = %d", id))
	wantText(t, resend(id), "Reactivate the user before resending their invite.")
	app.SQL(fmt.Sprintf("UPDATE users SET deactivated_at = NULL WHERE id = %d", id))
	app.SQL(fmt.Sprintf("UPDATE user_invites SET accepted_at = '2020-01-01 00:00:00' WHERE user_id = %d", id))
	wantText(t, resend(id), "User has already accepted their invite.")
	if got := app.Mail.Count(); got != mails {
		t.Errorf("%d mails for refused requests", got-mails)
	}
	if got := app.SQL("SELECT count(*) FROM users"); got != "3" {
		t.Errorf("%s users", got)
	}
}

func TestSettings_UserManagement(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	admin, c := settingsAdmin(t, app)
	id := app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse"})
	gone := app.CreateUser(harness.User{Email: "gus@example.test", Role: "admin", Deactivated: true})
	other := app.NewClient(t)
	wantRedirect(t, other.Login("bea@example.test", "correct-horse"), "/")
	addDevice(app, id, "0000")
	backdate(t, app, id)
	do := func(method string, user int64, action string, form url.Values) *harness.Response {
		return settingsForm(t, c, method, fmt.Sprintf("/settings/users/%d/%s", user, action), form)
	}
	role := func(v string) url.Values { return url.Values{"role": {v}} }

	before := snapshotUser(t, app, id)
	wantText(t, do(http.MethodPatch, id, "role", role("admin")), "Role updated.")
	wantEffects(t, "promotion", before, snapshotUser(t, app, id), fUpdated)
	if got := userColumn(app, id, "role"); got != "'admin'" {
		t.Errorf("role %s", got)
	}

	// The one acting admin is refused both ways, with a second admin or not.
	before = snapshotUser(t, app, admin)
	wantText(t, do(http.MethodPatch, admin, "role", role("member")), "You cannot demote yourself.")
	wantText(t, do(http.MethodPost, admin, "deactivate", url.Values{}), "You cannot deactivate yourself.")
	wantEffects(t, "self refusals", before, snapshotUser(t, app, admin))

	// A deactivated admin is not counted by the last-admin guard.
	wantText(t, do(http.MethodPatch, gone, "role", role("member")), "Role updated.")
	wantText(t, do(http.MethodPatch, id, "role", role("wizard")), "The selected role is invalid.")

	backdate(t, app, id)
	before = snapshotUser(t, app, id)
	wantText(t, do(http.MethodPost, id, "deactivate", url.Values{}), "User deactivated.")
	wantEffects(t, "deactivation", before, snapshotUser(t, app, id),
		fEpoch, fInvalidated, fToken, fDeactivated, fUpdated, fDevices, fSessions)
	// Its session row is gone, so it is a guest: no message.
	wantRedirect(t, other.Get(settingsPath), "/login")

	backdate(t, app, id)
	before = snapshotUser(t, app, id)
	wantText(t, do(http.MethodPost, id, "reactivate", url.Values{}), "User reactivated.")
	wantEffects(t, "reactivation", before, snapshotUser(t, app, id), fDeactivated, fUpdated)

	if got := do(http.MethodPost, admin, "reactivate", url.Values{}); got.Status != http.StatusOK {
		t.Errorf("reactivating an active user: %d", got.Status)
	}

	// A NUL byte after an id names no user.
	before = snapshotUser(t, app, id)
	for _, key := range []string{"%00", "%00abc"} {
		r := c.Submit(settingsPath, http.MethodPost, fmt.Sprintf("/settings/users/%d%s/deactivate", id, key), url.Values{})
		if r.Status != http.StatusNotFound {
			t.Errorf("deactivate %d%s: %d", id, key, r.Status)
		}
	}
	wantEffects(t, "a NUL in the id", before, snapshotUser(t, app, id))

	// The table is in binary order: capitals first.
	app.CreateUser(harness.User{Name: "amy", Email: "amy@example.test"})
	app.CreateUser(harness.User{Name: "Zed", Email: "zed@example.test"})
	page := c.Get(settingsPath).Body
	if zed, amy := strings.Index(page, "zed@example.test"), strings.Index(page, "amy@example.test"); zed < 0 || amy < zed {
		t.Errorf("zed at %d, amy at %d", zed, amy)
	}
}

// The switch is the same row in both apps. What follows it differs: PHP
// installs packages where Go checks its browser (planned difference 2).
func TestSettings_ScreenshotsFlag(t *testing.T) {
	harness.GoFrom(t, 9)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	_, c := settingsAdmin(t, app)
	// The instance has no browser: a passed check stands in the Go app, so
	// switching on queues nothing, as PHP's sync queue queues nothing.
	if app.Target == harness.TargetGo {
		app.SQL(`INSERT INTO kv (key, value) VALUES ('screenshots.chromium_check', '{"ok":true}')`)
	}
	for _, v := range []struct{ enabled, stored string }{{"0", "'false'"}, {"1", "'true'"}} {
		settingsForm(t, c, http.MethodPatch, "/settings/screenshots", url.Values{"enabled": {v.enabled}})
		wantSetting(t, app, "screenshots_enabled", v.stored)
	}
}
