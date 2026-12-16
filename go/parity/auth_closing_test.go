package parity

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// A request whose CSRF token is stale is refused before the remember cookie
// is read: 419, no remember-cookie Set-Cookie, and the session stays a
// guest's (architecture 5.3, spec correction 21). As on /offline, PHP's
// session save stores the recaller's user id in sessions.user_id for that
// guest session; the next request writes it back, so the count is compared
// after it (TestAuth_RememberCookieOnlyNeverReachesOffline).
func TestAuth_RememberCookieNotReadBeforeCSRF(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	a := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, a, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, a)
	signedIn := app.SQL("SELECT count(*) FROM sessions WHERE user_id IS NOT NULL")
	before := snapshotUser(t, app, id)

	c := app.NewClient(t)
	c.Get("/login") // a guest session with its own token
	r := send(t, app, c, call{method: http.MethodPost, path: "/logout",
		form:   url.Values{"_token": {"stale-token"}},
		header: map[string]string{"Cookie": cookie.Name + "=" + cookie.Value}})
	wantStatus(t, r, 419)
	wantNoRememberCookie(t, "stale token", r)
	wantRedirect(t, c.Get(signedInProbe), "/login") // the session holds no user
	if got := app.SQL("SELECT count(*) FROM sessions WHERE user_id IS NOT NULL"); got != signedIn {
		t.Errorf("signed-in sessions went from %s to %s", signedIn, got)
	}
	wantEffects(t, "stale token", before, snapshotUser(t, app, id))
}

// Logout forgets the remember-me cookie the request sent only when it is
// one the app could have issued: PHP's EncryptCookies turns a value that
// does not decrypt into null, so the guard forgets nothing, and Go leaves a
// value that does not parse alone.
func TestAuth_LogoutLeavesAGarbageRememberCookie(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	a := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, a, "bea@example.test", "correct-horse"), "/")
	name := rememberCookie(t, a).Name

	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	r := send(t, app, c, call{method: http.MethodPost, path: "/logout",
		form:   url.Values{"_token": {c.Token(signedInProbe)}},
		header: map[string]string{"Cookie": name + "=garbage"}})
	wantRedirect(t, r, "/login")
	wantNoRememberCookie(t, "logout with a garbage remember cookie", r)

	// The browser that holds a real one has it forgotten.
	r = a.Submit(signedInProbe, http.MethodPost, "/logout", nil)
	wantRedirect(t, r, "/login")
	set := setRememberCookies(r)
	if len(set) != 1 || set[0].MaxAge >= 0 {
		t.Errorf("logout with the real remember cookie: %v", set)
	}
}
