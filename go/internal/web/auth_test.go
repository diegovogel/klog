package web_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// D45: an array old email fails the string rule and renders an empty field
// (PHP's login.blade.php checks is_string before printing it).
func TestAuth_Login_ShouldRenderAnEmptyEmailFieldWhenTheOldEmailIsAnArray(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.Post("/login", url.Values{"email[]": {"a"}, "password": {"secret"}}, "Referer", "http://localhost/login").RedirectsTo("/login")
	page := cl.Get("/login").Status(200).Contains("The email field must be a string.")
	if !strings.Contains(page.Text(), `value=""`) {
		t.Errorf("the email field is not empty:\n%s", page.Text())
	}
}

// loginSignedInAs fails unless the client's session is signed in as id (0:
// a guest), as assertAuthenticatedAs and assertGuest.
func loginSignedInAs(t *testing.T, cl *testkit.Client, id int64) {
	t.Helper()
	if got := cl.Session().UserID; got != id {
		t.Errorf("the session is signed in as %d, want %d", got, id)
	}
}

// loginPost submits the login form.
func loginPost(cl *testkit.Client, email, password string, extra ...string) *testkit.Response {
	form := url.Values{"email": {email}, "password": {password}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	return cl.Post("/login", form)
}

func TestAuth_Login_ShouldShowTheLoginFormToGuests(t *testing.T) {
	testkit.New(t).Client(t).Get("/login").Status(200).Contains("Log in")
}

func TestAuth_Login_ShouldRedirectAuthenticatedUsersAwayFromLogin(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "ana@example.test", store.RoleMember))
	cl.Get("/login").RedirectsTo("/")
}

func TestAuth_Login_ShouldAuthenticateWithValidCredentials(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	cl := a.Client(t)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	loginSignedInAs(t, cl, u.ID)
}

func TestAuth_Login_ShouldShowAStayLoggedInCheckbox(t *testing.T) {
	testkit.New(t).Client(t).Get("/login").Status(200).Contains("Stay logged in").Contains(`name="remember"`)
}

func TestAuth_Login_ShouldSetARememberCookieWhenStayLoggedInIsChecked(t *testing.T) {
	for name, send := range map[string]func(cl *testkit.Client, email string) *testkit.Response{
		// A boolean true reaches the request only through JSON.
		"(true)": func(cl *testkit.Client, email string) *testkit.Response {
			return cl.PostJSON("/login", map[string]any{"email": email, "password": "secret123", "remember": true})
		},
		"('1')": func(cl *testkit.Client, email string) *testkit.Response {
			return loginPost(cl, email, "secret123", "remember", "1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
			cl := a.Client(t)
			res := send(cl, u.Email).RedirectsTo("/")
			loginSignedInAs(t, cl, u.ID)
			ck, ok := res.Cookie(auth.RememberCookie)
			if !ok || ck.Value == "" || ck.MaxAge != int(auth.RememberMaxAge.Seconds()) || !ck.HttpOnly || ck.Path != "/" {
				t.Fatalf("remember cookie %v", ck)
			}
			if ck.Value != a.Auth().RememberValue(a.User(t, u.ID)) {
				t.Error("the cookie does not match the stored row")
			}
		})
	}
}

func TestAuth_Login_ShouldNotSetARememberCookieWhenStayLoggedInIsUnchecked(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	cl := a.Client(t)
	res := loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	loginSignedInAs(t, cl, u.ID)
	if ck, ok := res.Cookie(auth.RememberCookie); ok {
		t.Errorf("remember cookie set: %v", ck)
	}
}

func TestAuth_Login_ShouldRejectInvalidCredentials(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl := a.Client(t)
	loginPost(cl, u.Email, "wrong-password").SessionHasErrors("default", "email")
	if got := cl.Session().Errors("default").First("email"); got != "These credentials do not match our records." {
		t.Errorf("email error %q", got)
	}
	loginSignedInAs(t, cl, 0)
}

func TestAuth_Login_ShouldRequireEmailAndPassword(t *testing.T) {
	testkit.New(t).Client(t).Post("/login", url.Values{}).SessionHasErrors("default", "email", "password")
}

func TestAuth_Login_ShouldThrottleAfter5FailedAttempts(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl := a.Client(t)
	for range 5 {
		loginPost(cl, u.Email, "wrong-password")
	}
	loginPost(cl, u.Email, "wrong-password").SessionHasErrors("default", "email")
	if got := cl.Session().Errors("default").First("email"); got != "Too many login attempts. Please try again in 60 seconds." {
		t.Errorf("email error %q", got)
	}
}

func TestAuth_Logout_ShouldLogOutAnAuthenticatedUser(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	cl := a.Client(t)
	cl.ActingAs(u)
	before := cl.Session()
	res := cl.Post("/logout", nil).RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
	after := cl.Session()
	if after.ID() == before.ID() || after.Token() == before.Token() {
		t.Error("logout kept the session ID or token")
	}
	if tok := a.User(t, u.ID).RememberToken.V; tok == "recaller-token" || len(tok) != 60 {
		t.Errorf("remember_token %q was not cycled", tok)
	} else {
		a.Sensitive(tok)
	}
	if ck, ok := res.Cookie(auth.DeviceCookie); !ok || ck.MaxAge >= 0 {
		t.Errorf("two_factor_remember not forgotten: %v", ck)
	}
	if ck, ok := res.Cookie(auth.RememberCookie); ok {
		t.Errorf("klog_remember forgotten though the request sent none: %v", ck)
	}
}

// clearUserDataFromStorage forgets the recaller cookie when the request
// sent one.
func TestLogout_ForgetsTheRememberCookieItWasSent(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	cl := a.Client(t)
	loginPost(cl, u.Email, "secret123", "remember", "1").RedirectsTo("/")
	res := cl.Post("/logout", nil).RedirectsTo("/login")
	if ck, ok := res.Cookie(auth.RememberCookie); !ok || ck.MaxAge >= 0 {
		t.Errorf("klog_remember not forgotten: %v", ck)
	}
	if _, ok := cl.Cookie(auth.RememberCookie); ok {
		t.Error("the browser still holds klog_remember")
	}
}

// rememberClient is a fresh browser holding only a valid klog_remember for
// u, over a server with the /probe row.
func rememberClient(t *testing.T, a *testkit.App, u store.User) (*testkit.Client, string) {
	t.Helper()
	value := a.Auth().RememberValue(a.User(t, u.ID))
	cl := probeClient(t, a)
	cl.SetCookie(auth.RememberCookie, value)
	return cl, value
}

// signedInSessions counts the sessions rows that carry a user.
func signedInSessions(t *testing.T, a *testkit.App) int {
	t.Helper()
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM sessions WHERE user_id IS NOT NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The remember cookie is read only by the auth, throttle and guest steps:
// /offline and /manifest.webmanifest (Public), an asset and a public file
// (Static) sign nobody in; /login (Guest) and a Member row do. D54: PHP
// still stores the user's id in sessions.user_id on the Public rows (the
// session handler asks the guard); Go writes it only at a login, so no
// signed-in session exists after them.
func TestRemember_OnlyWherePHPResolvesUser(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl, _ := rememberClient(t, a, u)
	cl.Get("/offline").Status(200)
	cl.Get("/manifest.webmanifest").Status(200)
	for _, path := range []string{server(t, a).Assets().URL("css/app.css"), "/robots.txt"} {
		if res := cl.Get(path).Status(200); res.Header.Get("Set-Cookie") != "" {
			t.Errorf("%s sets a cookie", path)
		}
	}
	if n := signedInSessions(t, a); n != 0 {
		t.Fatalf("%d signed-in sessions after the Public and Static rows", n)
	}
	loginSignedInAs(t, cl, 0)

	cl.Get("/login").RedirectsTo("/")
	loginSignedInAs(t, cl, u.ID)

	other, _ := rememberClient(t, a, u)
	other.Get("/probe").Status(200).Contains("probe ok")
	if n := signedInSessions(t, a); n != 2 {
		t.Errorf("%d signed-in sessions, want 2", n)
	}
}

// Laravel resolves the recaller after ValidateCsrfToken, so a POST with a
// stale token is a 419 and signs nobody in (no session rotated).
func TestRemember_NotBeforeCSRF(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl, _ := rememberClient(t, a, u)
	before := cl.Session()
	cl.Post("/logout", url.Values{"_token": {"stale-token-stale-token-stale-token-1234"}}).Status(419)
	after := cl.Session()
	if after.ID() != before.ID() || after.UserID != 0 || signedInSessions(t, a) != 0 {
		t.Errorf("the 419 rotated or signed in the session: %q to %q, user %d", before.ID(), after.ID(), after.UserID)
	}
}

// A cookie that fails a check signs nobody in and gets no Set-Cookie; the
// users row is untouched.
func TestRemember_BadCookieLeftAlone(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	valid := a.Auth().RememberValue(a.User(t, u.ID))
	flipped := []byte(valid)
	flipped[len(flipped)/2] ^= 1
	for name, value := range map[string]string{
		"tampered":     string(flipped),
		"garbage":      "nope",
		"unknown user": "999" + valid[strings.IndexByte(valid, '|'):],
	} {
		t.Run(name, func(t *testing.T) {
			before := a.User(t, u.ID)
			cl := probeClient(t, a)
			cl.SetCookie(auth.RememberCookie, value)
			res := cl.Get("/login").Status(200)
			if ck, ok := res.Cookie(auth.RememberCookie); ok {
				t.Errorf("Set-Cookie for the bad cookie: %v", ck)
			}
			if got, ok := cl.Cookie(auth.RememberCookie); !ok || got != value {
				t.Error("the browser lost the cookie")
			}
			cl.Get("/probe").RedirectsTo("/login")
			if after := a.User(t, u.ID); after != before {
				t.Errorf("users row changed: %+v", after)
			}
		})
	}
}

// A valid cookie of a deactivated user signs it in (retrieveByToken does
// not look at deactivated_at) and the user-active step kicks it at once:
// auth.failed, the remember cookie forgotten, remember_token unchanged.
func TestRemember_DeactivatedUserKicked(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Deactivated())
	cl, _ := rememberClient(t, a, u)
	res := cl.Get("/probe").RedirectsTo("/login")
	if ck, ok := res.Cookie(auth.RememberCookie); !ok || ck.MaxAge >= 0 {
		t.Errorf("klog_remember not forgotten: %v", ck)
	}
	if got := a.User(t, u.ID); got.RememberToken != u.RememberToken {
		t.Errorf("remember_token changed to %q", got.RememberToken.V)
	}
	loginSignedInAs(t, cl, 0)
	cl.Get("/login").Status(200).Contains("These credentials do not match our records.")
	if n := signedInSessions(t, a); n != 0 {
		t.Errorf("%d signed-in sessions left", n)
	}
}

// A session at an older epoch is kicked without cycling remember_token
// (logoutCurrentDevice, PR 59), and klog_remember is forgotten only when
// the request sent one.
func TestUserActive_KickLeavesRememberToken(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	cl := probeClient(t, a)
	cl.ActingAs(u)
	revokeVia(t, a, u.ID)
	res := cl.Get("/probe").RedirectsTo("/login")
	if tok := a.User(t, u.ID).RememberToken.V; tok != "recaller-token" {
		t.Errorf("remember_token became %q", tok)
	}
	if ck, ok := res.Cookie(auth.DeviceCookie); !ok || ck.MaxAge >= 0 {
		t.Errorf("two_factor_remember not forgotten: %v", ck)
	}
	if ck, ok := res.Cookie(auth.RememberCookie); ok {
		t.Errorf("klog_remember forgotten though not sent: %v", ck)
	}
	loginSignedInAs(t, cl, 0)
}

// The kick starts a new session (new ID and token) that carries auth.failed
// on email, JSON requests included.
func TestUserActive_KickFlashesAuthFailed(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	for _, json := range []bool{false, true} {
		cl := probeClient(t, a)
		cl.ActingAs(u)
		before := cl.Session()
		revokeVia(t, a, u.ID)
		var res *testkit.Response
		if json {
			res = cl.Get("/probe", "Accept", "application/json")
		} else {
			res = cl.Get("/probe")
		}
		res.RedirectsTo("/login")
		after := cl.Session()
		if after.ID() == before.ID() || after.Token() == before.Token() {
			t.Error("the kick kept the session ID or token")
		}
		if got := after.Errors("default").First("email"); got != "These credentials do not match our records." {
			t.Errorf("json %v: email error %q", json, got)
		}
		cl.Get("/login").Status(200).Contains("These credentials do not match our records.")
	}
}

// revokeVia is User::revokeSessions() (everyDevice false), in one Write.
func revokeVia(t *testing.T, a *testkit.App, userID int64) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := a.Auth().Revoke(tx.Context(), tx, userID, auth.Revocation{}, auth.Keep{})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The session cookie keeps working across the login: the login rotates the
// session ID and the CSRF token, as regenerate() does.
func TestLogin_RotatesTheSession(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl := a.Client(t)
	before := cl.Session()
	res := loginPost(cl, u.Email, "password").RedirectsTo("/")
	after := cl.Session()
	if after.ID() == before.ID() || after.Token() == before.Token() || after.UserID != u.ID {
		t.Errorf("login kept the session ID or token")
	}
	if ck, ok := res.Cookie(session.CookieName); !ok || ck.Value != after.ID() {
		t.Errorf("session cookie %v", ck)
	}
}

// redirect()->intended('/'): a guest sent to /login from a Member page
// lands there after logging in.
func TestLogin_RedirectsToTheIntendedURL(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl := probeClient(t, a)
	cl.Get("/probe?x=1").RedirectsTo("/login")
	loginPost(cl, u.Email, "password").RedirectsTo("/probe?x=1")
	cl.Get("/probe").Status(http.StatusOK)
}

// rememberPreviousKeyApp is an app with a previous secret, and the
// klog_remember value for u issued under that secret.
func rememberPreviousKeyApp(t *testing.T, userOpts ...testkit.UserOption) (*testkit.App, store.User, string) {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte("web-previous-secret-not-real-123"))
	previous, err := secret.ParseKey(secret.New(encoded))
	if err != nil {
		t.Fatal(err)
	}
	a := testkit.New(t, testkit.WithEnv("KLOG_PREVIOUS_SECRETS="+encoded))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, append([]testkit.UserOption{testkit.RememberToken("recaller-token")}, userOpts...)...)
	old := auth.New(auth.Options{Now: a.Clock().Now, Rand: strings.NewReader(""), RememberKeys: [][]byte{previous.Subkey(secret.LabelRemember)}})
	return a, u, old.RememberValue(a.User(t, u.ID))
}

// A cookie that matched under a previous secret signs the user in and is
// re-issued under the current one, with the same attributes as at login.
func TestRemember_PreviousKeyReissued(t *testing.T) {
	a, u, issued := rememberPreviousKeyApp(t)
	cl := probeClient(t, a)
	cl.SetCookie(auth.RememberCookie, issued)
	res := cl.Get("/probe").Status(200)
	loginSignedInAs(t, cl, u.ID)
	ck, ok := res.Cookie(auth.RememberCookie)
	if !ok || ck.Value != a.Auth().RememberValue(a.User(t, u.ID)) || ck.MaxAge != int(auth.RememberMaxAge.Seconds()) || !ck.HttpOnly || ck.Path != "/" {
		t.Fatalf("re-issued cookie %v", ck)
	}
}

// clearUserDataFromStorage unqueues the recaller before it forgets it: a
// deactivated user whose previous-secret cookie the remember step just
// re-issued gets only the forget, never the new value as well.
func TestUserActive_KickUnqueuesTheReissuedRememberCookie(t *testing.T) {
	a, _, issued := rememberPreviousKeyApp(t, testkit.Deactivated())
	cl := probeClient(t, a)
	cl.SetCookie(auth.RememberCookie, issued)
	res := cl.Get("/probe").RedirectsTo("/login")
	var lines []string
	for _, l := range res.Header.Values("Set-Cookie") {
		if strings.HasPrefix(l, auth.RememberCookie+"=") {
			lines = append(lines, l)
		}
	}
	if ck, ok := res.Cookie(auth.RememberCookie); len(lines) != 1 || !ok || ck.MaxAge >= 0 {
		t.Errorf("klog_remember Set-Cookie lines %q, want only the forget", lines)
	}
}
