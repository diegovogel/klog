package parity

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The users-row effects of the remember cookie, the user-active kick and the
// invite accept (architecture 5.3 and 17, phase 4: written against PHP
// first). Each case snapshots the user's row, its remembered devices and its
// signed-in sessions before and after a step, and names the fields the step
// may change: every other field must be byte for byte the same.
//
// Revocations go through SQL here, not through the settings routes, which
// phase 9 builds: bumping session_epoch alone is what "log out other
// devices" does to the other sessions, without the password rehash.

// The fields of userEffects, as wantEffects names them.
const (
	fEpoch       = "session_epoch"
	fInvalidated = "session_invalidated_at"
	fToken       = "remember_token"
	fDeactivated = "deactivated_at"
	fUpdated     = "updated_at"
	fPassword    = "password"
	fName        = "name"
	fDevices     = "devices"
	fSessions    = "sessions"
)

var effectFields = []string{fEpoch, fInvalidated, fToken, fDeactivated, fUpdated, fPassword, fName, fDevices, fSessions}

// userEffects is one user's row as SQLite quotes it (NULL stays NULL), plus
// the count of its remembered devices and of the sessions signed in as it.
type userEffects map[string]string

func snapshotUser(t *testing.T, app *harness.Instance, id int64) userEffects {
	t.Helper()
	out := app.SQL(fmt.Sprintf(`SELECT quote(session_epoch), quote(session_invalidated_at), quote(remember_token),
  quote(deactivated_at), quote(updated_at), quote(password), quote(name),
  (SELECT count(*) FROM two_factor_remembered_devices WHERE user_id = %[1]d),
  (SELECT count(*) FROM sessions WHERE user_id = %[1]d)
FROM users WHERE id = %[1]d`, id))
	cols := strings.Split(out, "|")
	if len(cols) != len(effectFields) {
		t.Fatalf("user %d: got %q", id, out)
	}
	e := userEffects{}
	for i, f := range effectFields {
		e[f] = cols[i]
	}
	return e
}

// wantEffects fails for a field outside changed that differs, and for a
// field in changed that does not.
func wantEffects(t *testing.T, step string, before, after userEffects, changed ...string) {
	t.Helper()
	for _, f := range effectFields {
		moved := before[f] != after[f]
		switch want := slices.Contains(changed, f); {
		case moved && !want:
			t.Errorf("%s changed %s: %s became %s", step, f, before[f], after[f])
		case !moved && want:
			t.Errorf("%s left %s at %s", step, f, before[f])
		}
	}
}

// backdate moves updated_at into the past, so a step that writes it shows
// even within the second the fixture was made.
func backdate(t *testing.T, app *harness.Instance, id int64) {
	t.Helper()
	app.SQL(fmt.Sprintf("UPDATE users SET updated_at = '2020-01-01 00:00:00' WHERE id = %d", id))
}

// isRememberCookie is the remember-me cookie of either target: Laravel's
// remember_web_<sha1 of the guard class>, or the Go app's klog_remember.
func isRememberCookie(name string) bool {
	return name == "klog_remember" || strings.HasPrefix(name, "remember_web_")
}

// rememberCookie is the remember-me cookie c holds; the test fails without one.
func rememberCookie(t *testing.T, c *harness.Client) *http.Cookie {
	t.Helper()
	for _, ck := range c.Cookies() {
		if isRememberCookie(ck.Name) {
			return ck
		}
	}
	t.Fatal("the browser holds no remember-me cookie")
	return nil
}

// setRememberCookies are the remember-me cookies a response sets or forgets.
func setRememberCookies(r *harness.Response) []*http.Cookie {
	var out []*http.Cookie
	for _, ck := range (&http.Response{Header: r.Header}).Cookies() {
		if isRememberCookie(ck.Name) {
			out = append(out, ck)
		}
	}
	return out
}

func wantNoRememberCookie(t *testing.T, step string, r *harness.Response) {
	t.Helper()
	if set := setRememberCookies(r); len(set) > 0 {
		t.Errorf("%s: the response sets the remember-me cookie: %v", step, set[0])
	}
}

// getWithCookie sends GET path from a browser holding only ck (and what
// the browser gathered before, if anything).
func getWithCookie(t *testing.T, app *harness.Instance, c *harness.Client, path string, ck *http.Cookie) *harness.Response {
	t.Helper()
	return send(t, app, c, call{method: http.MethodGet, path: path,
		header: map[string]string{"Cookie": ck.Name + "=" + ck.Value}})
}

func loginRemembered(t *testing.T, c *harness.Client, email, password string) *harness.Response {
	t.Helper()
	return c.Submit("/login", http.MethodPost, "/login", url.Values{"email": {email}, "password": {password}, "remember": {"1"}})
}

// The challenge page is the probe for "signed in": it needs a session user
// (auth, user-active) and sends one without 2FA home. GET / is phase 5.
const signedInProbe = "/two-factor/challenge"

func TestAuth_RememberCookieLogsIn(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	backdate(t, app, id)
	start := snapshotUser(t, app, id)

	a := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, a, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, a)
	afterLogin := snapshotUser(t, app, id)
	// The token is set without touching updated_at (Laravel saves it with
	// timestamps off); the password is already at the configured cost.
	wantEffects(t, "login with remember", start, afterLogin, fToken, fSessions)
	if afterLogin[fToken] == "NULL" || afterLogin[fSessions] != "1" {
		t.Errorf("after login: remember_token %s, %s signed-in sessions", afterLogin[fToken], afterLogin[fSessions])
	}

	// Another browser with only the cookie is signed in by it.
	b := app.NewClient(t)
	r := getWithCookie(t, app, b, "/login", cookie)
	wantRedirect(t, r, "/")
	wantNoRememberCookie(t, "remember login", r)
	wantRedirect(t, b.Get(signedInProbe), "/") // the session itself now holds the user
	afterRecall := snapshotUser(t, app, id)
	wantEffects(t, "remember login", afterLogin, afterRecall, fSessions)
	if afterRecall[fSessions] != "2" {
		t.Errorf("after the remember login: %s signed-in sessions, want 2", afterRecall[fSessions])
	}

	// A browser without it is not.
	wantRedirect(t, app.NewClient(t).Get(signedInProbe), "/login")
}

// Spec correction 3 (PR 59): the kick of a stale session does not cycle
// remember_token, so the remember cookie of the device that revoked the
// others keeps working.
func TestAuth_ActingDeviceRememberCookieSurvives(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	backdate(t, app, id)

	acting := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, acting, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, acting)
	other := app.NewClient(t)
	wantRedirect(t, other.Login("ana@example.test", "correct-horse"), "/")

	app.SQL(fmt.Sprintf("UPDATE users SET session_epoch = session_epoch + 1, session_invalidated_at = '2020-01-02 00:00:00' WHERE id = %d", id))
	before := snapshotUser(t, app, id)

	kick := other.Get(signedInProbe)
	wantRedirect(t, kick, "/login")
	wantText(t, other.Follow(kick), msgAuthFailed)
	afterKick := snapshotUser(t, app, id)
	// Only the kicked session stops counting; remember_token is untouched.
	wantEffects(t, "kick", before, afterKick, fSessions)

	fresh := app.NewClient(t)
	wantRedirect(t, getWithCookie(t, app, fresh, "/login", cookie), "/")
	wantRedirect(t, fresh.Get(signedInProbe), "/") // signed in at the current epoch, not stale
	wantEffects(t, "remember login", afterKick, snapshotUser(t, app, id), fSessions)
}

// Logout cycles remember_token (SessionGuard::logout), so device B's
// remember cookie stops working when device A logs out; only the token and
// the signed-in sessions change (architecture 5.3, the Logout row). The
// user has email 2FA so the challenge page carries the logout form's token.
func TestAuth_LogoutCyclesRememberToken(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse", TwoFactor: "email"})
	backdate(t, app, id)

	b := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, b, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, b)
	wantRedirect(t, getWithCookie(t, app, app.NewClient(t), "/login", cookie), "/") // it works before
	a := app.NewClient(t)
	wantRedirect(t, a.Login("ana@example.test", "correct-horse"), "/")
	before := snapshotUser(t, app, id)

	wantRedirect(t, a.Submit(signedInProbe, http.MethodPost, "/logout", nil), "/login")
	after := snapshotUser(t, app, id)
	wantEffects(t, "logout", before, after, fToken, fSessions)
	if after[fToken] == "NULL" {
		t.Error("logout left no remember_token")
	}

	r := getWithCookie(t, app, app.NewClient(t), "/login", cookie)
	wantStatus(t, r, http.StatusOK)
	wantNoRememberCookie(t, "B's cookie after A's logout", r)
	wantEffects(t, "B's cookie after A's logout", after, snapshotUser(t, app, id))
}

// A valid remember cookie of a deactivated user signs it in (the recaller
// does not look at deactivated_at), and user-active kicks it at once: the
// remember cookie is forgotten, remember_token is kept.
func TestAuth_DeactivatedKickKeepsRememberToken(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	backdate(t, app, id)

	a := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, a, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, a)

	// deactivated_at alone: the settings route (phase 9) would also cycle the
	// token and delete the sessions, which is not what is tested here.
	app.SQL(fmt.Sprintf("UPDATE users SET deactivated_at = '2020-01-02 00:00:00' WHERE id = %d", id))
	before := snapshotUser(t, app, id)

	// The signed-in session is kicked on its next request.
	kick := a.Get(signedInProbe)
	wantRedirect(t, kick, "/login")
	wantText(t, a.Follow(kick), msgAuthFailed)
	afterKick := snapshotUser(t, app, id)
	wantEffects(t, "kick of the signed-in session", before, afterKick, fSessions)
	if afterKick[fSessions] != "0" {
		t.Errorf("after the kick: %s signed-in sessions, want 0", afterKick[fSessions])
	}

	// The remember cookie signs the user in again, and is kicked again.
	b := app.NewClient(t)
	kick = getWithCookie(t, app, b, signedInProbe, cookie)
	wantRedirect(t, kick, "/login")
	forgotten := setRememberCookies(kick)
	if len(forgotten) != 1 || forgotten[0].MaxAge >= 0 {
		t.Errorf("the kick of a remember login should forget the remember-me cookie, set %v", forgotten)
	}
	wantText(t, b.Follow(kick), msgAuthFailed)
	wantEffects(t, "kick of the remember login", afterKick, snapshotUser(t, app, id))
}

// A remember cookie that fails a check signs nobody in and is left alone:
// no Set-Cookie for it, and the users row is untouched.
func TestAuth_BadRememberCookieLeftAlone(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	otherHash := app.SQL(fmt.Sprintf("SELECT password FROM users WHERE id = %d",
		app.CreateUser(harness.User{Email: "bo@example.test", Password: "another-pass"})))
	backdate(t, app, id)

	a := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, a, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, a)
	ownHash := app.SQL(fmt.Sprintf("SELECT password FROM users WHERE id = %d", id))

	refused := func(step string, ck *http.Cookie) {
		t.Helper()
		before := snapshotUser(t, app, id)
		c := app.NewClient(t)
		r := getWithCookie(t, app, c, "/login", ck)
		wantStatus(t, r, 200) // still a guest: the login form
		wantNoRememberCookie(t, step, r)
		wantRedirect(t, c.Get(signedInProbe), "/login")
		wantEffects(t, step, before, snapshotUser(t, app, id))
	}

	tampered := *cookie
	mid := len(tampered.Value) / 2
	flip := byte('A')
	if tampered.Value[mid] == flip {
		flip = 'B'
	}
	tampered.Value = tampered.Value[:mid] + string(flip) + tampered.Value[mid+1:]
	refused("tampered value", &tampered)

	// Well formed, but the password it was issued for is no longer stored.
	app.SQL(fmt.Sprintf("UPDATE users SET password = '%s' WHERE id = %d", otherHash, id))
	refused("password changed", cookie)
	app.SQL(fmt.Sprintf("UPDATE users SET password = '%s' WHERE id = %d", ownHash, id))

	// Well formed, but remember_token is another one now.
	app.SQL(fmt.Sprintf("UPDATE users SET remember_token = 'another-token-another-token-another-token-another-token-12' WHERE id = %d", id))
	refused("token changed", cookie)

	// Well formed, but no token is stored: refused before any comparison.
	app.SQL(fmt.Sprintf("UPDATE users SET remember_token = NULL WHERE id = %d", id))
	refused("token NULL", cookie)
	app.SQL(fmt.Sprintf("UPDATE users SET remember_token = '' WHERE id = %d", id))
	refused("token empty", cookie)
}

// /offline is outside every step that resolves the user: a request there with
// only a valid remember cookie signs nobody in. The session that request
// starts is a guest's on its next request, and the users row is untouched.
//
// PHP stores that guest session with sessions.user_id set to the cookie's
// user: DatabaseSessionHandler asks the guard for the user id while it saves
// the session, which runs the recaller after the payload was already
// serialized without the login. The next request on the session writes
// user_id back to NULL. That column is storage only (no request reads it),
// so the count is compared after the next request, where both apps agree.
func TestAuth_RememberCookieOnlyNeverReachesOffline(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	backdate(t, app, id)

	a := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, a, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, a)
	before := snapshotUser(t, app, id)
	signedIn := app.SQL("SELECT count(*) FROM sessions WHERE user_id IS NOT NULL")

	c := app.NewClient(t)
	r := getWithCookie(t, app, c, "/offline", cookie)
	wantStatus(t, r, 200)
	wantNoRememberCookie(t, "offline", r)
	// /offline starts a session (klog-session on PHP, klog_session on Go), so
	// the probe below reads that session and not a fresh one.
	if !slices.ContainsFunc((&http.Response{Header: r.Header}).Cookies(), func(ck *http.Cookie) bool {
		return (ck.Name == "klog-session" || ck.Name == "klog_session") && ck.Value != ""
	}) {
		t.Fatalf("/offline started no session: %q", r.Header.Values("Set-Cookie"))
	}
	wantRedirect(t, c.Get(signedInProbe), "/login") // the session /offline started holds no user
	if got := app.SQL("SELECT count(*) FROM sessions WHERE user_id IS NOT NULL"); got != signedIn {
		t.Errorf("signed-in sessions went from %s to %s", signedIn, got)
	}
	wantEffects(t, "offline", before, snapshotUser(t, app, id))
}

// Accepting an invite writes the name, the password and updated_at, marks
// the invite accepted, and signs in at the row's epoch; the revocation
// columns and remember_token stay as they were. The epoch starts above 0, so
// a login stamped with any other epoch is kicked by the probe.
func TestAuth_InviteAccept(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Name: "Invited", Email: "new@example.test", Password: "stub-password-nobody-knows"})
	token := strings.Repeat("k", 32) + strings.Repeat("7", 32)
	app.SQL(fmt.Sprintf(`INSERT INTO user_invites (user_id, token, expires_at, created_at, updated_at)
VALUES (%d, '%s', datetime('now', '+2 days'), '2020-01-01 00:00:00', '2020-01-01 00:00:00')`, id, token))
	app.SQL(fmt.Sprintf("UPDATE users SET session_epoch = 2, session_invalidated_at = '2020-01-02 00:00:00' WHERE id = %d", id))
	backdate(t, app, id)
	before := snapshotUser(t, app, id)

	c := app.NewClient(t)
	page := "/invites/" + token
	show := c.Get(page)
	wantStatus(t, show, 200)
	if !strings.Contains(show.Body, `value="new@example.test"`) {
		t.Errorf("the invite page does not show the invited address:\n%.600s", show.Body)
	}
	wantRedirect(t, c.Submit(page, http.MethodPost, page, url.Values{
		"name": {"Renamed"}, "password": {"brand-new-pass"}, "password_confirmation": {"brand-new-pass"},
	}), "/")
	wantRedirect(t, c.Get(signedInProbe), "/")

	after := snapshotUser(t, app, id)
	wantEffects(t, "accept", before, after, fName, fPassword, fUpdated, fSessions)
	if after[fName] != "'Renamed'" || after[fSessions] != "1" {
		t.Errorf("after accept: name %s, %s signed-in sessions", after[fName], after[fSessions])
	}
	invite := app.Rows(fmt.Sprintf("SELECT accepted_at IS NOT NULL AS accepted, user_invites.updated_at != '2020-01-01 00:00:00' AS touched, email_verified_at IS NOT NULL AS verified FROM user_invites JOIN users ON users.id = user_invites.user_id WHERE users.id = %d", id))
	if len(invite) != 1 || fmt.Sprint(invite[0]["accepted"]) != "1" || fmt.Sprint(invite[0]["touched"]) != "1" || fmt.Sprint(invite[0]["verified"]) != "1" {
		t.Errorf("invite after accept: %v", invite)
	}

	// The new password signs in; the token is spent.
	wantRedirect(t, app.NewClient(t).Login("new@example.test", "brand-new-pass"), "/")
	wantStatus(t, app.NewClient(t).Get(page), 404)
}
