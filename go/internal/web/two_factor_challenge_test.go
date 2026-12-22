package web_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/TwoFactorChallengeTest.php. PHP's actingAs leaves
// the session without two_factor_confirmed, which is
// testkit.PendingTwoFactor here; withSession(['two_factor_confirmed' =>
// true]) is ActingAs's default. Helpers here are prefixed "tfa".

const tfaChallenge = "/two-factor/challenge"

// tfaUser is a member with two-factor confirmed by method.
func tfaUser(t *testing.T, a *testkit.App, method store.TwoFactorMethod, opts ...testkit.UserOption) store.User {
	t.Helper()
	return a.CreateUser(t, "bea@example.test", store.RoleMember, append([]testkit.UserOption{testkit.TwoFactor(method)}, opts...)...)
}

// tfaPending is a client signed in as u, the challenge not passed.
func tfaPending(t *testing.T, a *testkit.App, u store.User) *testkit.Client {
	t.Helper()
	cl := client(t, a)
	cl.ActingAs(u, testkit.PendingTwoFactor())
	return cl
}

// tfaIssue is $service->issueEmailCode($user).
func tfaIssue(t *testing.T, a *testkit.App, u store.User) string {
	t.Helper()
	code, err := a.Auth().IssueEmailCode(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// tfaRemember is $service->generateRememberToken($user).
func tfaRemember(t *testing.T, a *testkit.App, u store.User) string {
	t.Helper()
	token, _, err := a.Auth().RememberDevice(context.Background(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(token)
	return token
}

// tfaCodeError is the session's error on code after a redirect.
func tfaCodeError(cl *testkit.Client) string { return cl.Session().Errors("default").First("code") }

// tfaPassed checks that the client's session passed the challenge with no
// error flashed: a failed attempt also redirects to "/" (back() without a
// Referer), so the redirect alone proves nothing.
func tfaPassed(t *testing.T, cl *testkit.Client) {
	t.Helper()
	sess := cl.Session()
	if !sess.TwoFactorOK {
		t.Error("the session did not pass the challenge")
	}
	if e := sess.Errors("default").First("code"); e != "" {
		t.Errorf("error on code: %q", e)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_MiddlewareRedirect_RedirectsUsersWith2faEnabledToTheChallengePage(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	tfaPending(t, a, u).Get("/").RedirectsTo(tfaChallenge)
}

func TestTwoFactorChallenge_TwoFactorChallenge_MiddlewareRedirect_AllowsUsersWithout2faToAccessProtectedRoutes(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	tfaPending(t, a, u).Get("/").Status(200).Contains("No memories yet")
}

func TestTwoFactorChallenge_TwoFactorChallenge_MiddlewareRedirect_AllowsAccessWhenSessionHasTwoFactorConfirmed(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := client(t, a)
	cl.ActingAs(u)
	cl.Get("/").Status(200)
}

func TestTwoFactorChallenge_TwoFactorChallenge_MiddlewareRedirect_AllowsAccessWithAValidRememberCookie(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	token := tfaRemember(t, a, u)
	cl := tfaPending(t, a, u)
	cl.SetCookie(auth.DeviceCookie, token)
	cl.Get("/").Status(200)
	// The device vouched for the session, which now counts as passed, and
	// the device was used now.
	if !cl.Session().TwoFactorOK {
		t.Error("the session is not marked as passed")
	}
	var lastUsed store.Text
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT last_used_at FROM two_factor_remembered_devices WHERE user_id = ?`,
		u.ID).Scan(&lastUsed); err != nil || lastUsed.V != store.FormatTime(a.Clock().Now()) {
		t.Errorf("last_used_at %+v, %v", lastUsed, err)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_MiddlewareRedirect_RedirectsWithAnInvalidRememberCookie(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	cl.SetCookie(auth.DeviceCookie, "invalid-token")
	cl.Get("/").RedirectsTo(tfaChallenge)
}

// TestTwoFactorChallenge_RememberCookieOfAnotherUser: user A's device
// cookie does not let user B skip the challenge, and "0" is no cookie.
func TestTwoFactorChallenge_RememberCookieOfAnotherUser(t *testing.T) {
	a := testkit.New(t)
	other := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail))
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	cl.SetCookie(auth.DeviceCookie, tfaRemember(t, a, other))
	cl.Get("/").RedirectsTo(tfaChallenge)
	cl.SetCookie(auth.DeviceCookie, "0")
	cl.Get("/").RedirectsTo(tfaChallenge)
}

func TestTwoFactorChallenge_TwoFactorChallenge_ShowChallenge_ShowsTheChallengePageForEmail2faUsers(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	tfaPending(t, a, u).Get(tfaChallenge).Status(200).
		Contains("A verification code has been sent to your email.").
		Contains("Resend code")
	if got := a.Mail().To(u.Email); len(got) != 1 || got[0].Subject != "Klog \u2014 Your verification code" {
		t.Errorf("mails %+v", got)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_ShowChallenge_ShowsTheChallengePageForAuthenticatorUsersWithoutSendingEmail(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorAuthenticator)
	page := tfaPending(t, a, u).Get(tfaChallenge).Status(200).Contains("Enter the code from your authenticator app.")
	if strings.Contains(page.Text(), "Resend code") {
		t.Error("the authenticator page offers a resend")
	}
	if n := len(a.Mail().Sent()); n != 0 {
		t.Errorf("%d mails sent", n)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_ShowChallenge_RedirectsToHomeIf2faIsNotEnabled(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	tfaPending(t, a, u).Get(tfaChallenge).RedirectsTo("/")
}

func TestTwoFactorChallenge_TwoFactorChallenge_ShowChallenge_RedirectsToHomeIfAlreadyConfirmed(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := client(t, a)
	cl.ActingAs(u)
	cl.Get(tfaChallenge).RedirectsTo("/")
	if n := len(a.Mail().Sent()); n != 0 {
		t.Errorf("%d mails sent", n)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_VerifiesAValidEmailCodeAndRedirectsToHome(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	code := tfaIssue(t, a, u)
	cl := tfaPending(t, a, u)
	sessionID := cl.Session().ID()
	cl.Post(tfaChallenge, url.Values{"code": {code}, "recovery": {"0"}}).RedirectsTo("/")
	cl.Get("/").Status(200)
	// Passing the challenge keeps the session id (5.2).
	if cl.Session().ID() != sessionID {
		t.Error("the session id changed")
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_RejectsAnInvalidCode(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	cl.Post(tfaChallenge, url.Values{"code": {"000000"}, "recovery": {"0"}}).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); got != "The provided code is invalid." {
		t.Errorf("error %q", got)
	}
	cl.Get("/").RedirectsTo(tfaChallenge)
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_VerifiesAValidRecoveryCode(t *testing.T) {
	a := testkit.New(t)
	codes, err := a.Auth().GenerateRecoveryCodes()
	if err != nil {
		t.Fatal(err)
	}
	u := tfaUser(t, a, store.TwoFactorEmail, testkit.RecoveryCodes(codes...))
	first := tfaPending(t, a, u)
	first.Post(tfaChallenge, url.Values{"code": {codes[0]}, "recovery": {"1"}}).RedirectsTo("/")
	tfaPassed(t, first)
	// Spent: another session cannot use it again.
	cl := tfaPending(t, a, u)
	cl.Post(tfaChallenge, url.Values{"code": {codes[0]}, "recovery": {"1"}}).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); got != "The provided code is invalid." {
		t.Errorf("error %q", got)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_StaysInRecoveryModeAfterARefusedRecoveryCode(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	refused := func(recovery, message string) {
		t.Helper()
		cl.Get(tfaChallenge)
		cl.Post(tfaChallenge, url.Values{"code": {"WRONG-CODES"}, "recovery": {recovery}})
		page := cl.Get(tfaChallenge).Status(200).Contains(message).Text()
		if strings.Contains(page, "document.getElementById('toggle-recovery').click();") != (recovery == "1") {
			t.Errorf("recovery %s, %q: wrong mode", recovery, message)
		}
		if strings.Contains(page, "WRONG-CODES") {
			t.Error("the page holds the submitted code")
		}
	}
	for range 4 {
		refused("1", "The provided code is invalid.")
	}
	refused("0", "The provided code is invalid.")
	refused("1", "Too many attempts.")
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_SetsARememberCookieWhenRequested(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	code := tfaIssue(t, a, u)
	res := tfaPending(t, a, u).Post(tfaChallenge, url.Values{"code": {code}, "recovery": {"0"}, "remember": {"1"}}).RedirectsTo("/")
	ck, ok := res.Cookie(auth.DeviceCookie)
	if !ok || len(ck.Value) != 64 || ck.MaxAge != 30*24*60*60 || !ck.HttpOnly || ck.Path != "/" {
		t.Fatalf("cookie %+v", ck)
	}
	// The cookie is a device of this user: a new session skips the challenge.
	cl := tfaPending(t, a, u)
	cl.SetCookie(auth.DeviceCookie, ck.Value)
	cl.Get("/").Status(200)
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_DoesNotSetARememberCookieWhenNotRequested(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	code := tfaIssue(t, a, u)
	cl := tfaPending(t, a, u)
	res := cl.Post(tfaChallenge, url.Values{"code": {code}, "recovery": {"0"}}).RedirectsTo("/")
	tfaPassed(t, cl)
	if ck, ok := res.Cookie(auth.DeviceCookie); ok {
		t.Errorf("cookie %+v", ck)
	}
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM two_factor_remembered_devices`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d devices, %v", n, err)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_VerifyCode_RateLimitsAfterTooManyFailedAttempts(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	for range 5 {
		cl.Post(tfaChallenge, url.Values{"code": {"000000"}, "recovery": {"0"}})
	}
	cl.Post(tfaChallenge, url.Values{"code": {"000000"}, "recovery": {"0"}}).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); !strings.Contains(got, "Too many attempts") {
		t.Errorf("error %q", got)
	}
	// Even the right code is refused until the window passes.
	code := tfaIssue(t, a, u)
	cl.Post(tfaChallenge, url.Values{"code": {code}}).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); got != "Too many attempts. Please wait before trying again." {
		t.Errorf("error %q", got)
	}
}

// TestTwoFactorChallenge_VerifyValidatesFirst: TwoFactorChallengeRequest's
// rules run before the limiter, and a failure there counts nothing.
func TestTwoFactorChallenge_VerifyValidatesFirst(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	for range 6 {
		cl.Post(tfaChallenge, url.Values{"recovery": {"maybe"}}).SessionHasErrors("default", "code", "recovery")
	}
	code := tfaIssue(t, a, u)
	cl.Post(tfaChallenge, url.Values{"code": {code}}).RedirectsTo("/")
	tfaPassed(t, cl)
}

func TestTwoFactorChallenge_TwoFactorChallenge_ResendCode_ResendsAnEmailCode(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	res := cl.Post("/two-factor/resend", nil)
	if res.Code != 302 {
		t.Fatalf("status %d", res.Code)
	}
	if v, ok := cl.Session().Get("status"); !ok || string(v) != `"A new code has been sent to your email."` {
		t.Errorf("status flash %s", v)
	}
	if got := a.Mail().To(u.Email); len(got) != 1 {
		t.Errorf("%d mails", len(got))
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_ResendCode_DoesNotSendForAuthenticatorMethod(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorAuthenticator)
	if res := tfaPending(t, a, u).Post("/two-factor/resend", nil); res.Code != 302 {
		t.Fatalf("status %d", res.Code)
	}
	if n := len(a.Mail().Sent()); n != 0 {
		t.Errorf("%d mails sent", n)
	}
}

func TestTwoFactorChallenge_TwoFactorChallenge_ResendCode_RateLimitsResendTo5PerMinute(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	for i := range 5 {
		if res := cl.Post("/two-factor/resend", nil); res.Code != 302 {
			t.Fatalf("resend %d: status %d", i+1, res.Code)
		}
	}
	cl.Post("/two-factor/resend", nil).Status(429)
	if n := len(a.Mail().Sent()); n != 5 {
		t.Errorf("%d mails sent, want 5", n)
	}
}

// TestResend_OnlyForEnabledEmail: the resend mails only a user whose
// two-factor is enabled (method and confirmation) by email, and answers
// the same either way.
func TestResend_OnlyForEnabledEmail(t *testing.T) {
	a := testkit.New(t)
	for _, c := range []struct {
		name   string
		method store.TwoFactorMethod
		mails  int
		unconf bool
	}{
		{"email", store.TwoFactorEmail, 1, false},
		{"email, unconfirmed", store.TwoFactorEmail, 0, true},
		{"authenticator", store.TwoFactorAuthenticator, 0, false},
		{"none", "", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a.Mail().Reset()
			email := strings.ReplaceAll(c.name, " ", "") + "@example.test"
			email = strings.ReplaceAll(email, ",", "")
			var opts []testkit.UserOption
			if c.method != "" {
				opts = append(opts, testkit.TwoFactor(c.method))
			}
			u := a.CreateUser(t, email, store.RoleMember, opts...)
			if c.unconf {
				if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
					_, err := tx.ExecContext(tx.Context(), `UPDATE users SET two_factor_confirmed_at = NULL WHERE id = ?`, u.ID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			cl := tfaPending(t, a, u)
			cl.Post("/two-factor/resend", nil, "Referer", "http://localhost/two-factor/challenge").RedirectsTo(tfaChallenge)
			if v, ok := cl.Session().Get("status"); !ok || string(v) != `"A new code has been sent to your email."` {
				t.Errorf("status flash %s", v)
			}
			if n := len(a.Mail().Sent()); n != c.mails {
				t.Errorf("%d mails, want %d", n, c.mails)
			}
		})
	}
}

// TestTwoFactorStep_NoIntendedURL: the redirect to the challenge stores no
// intended URL (redirect()->route()), so a user who first asked for
// /search lands on "/" after the challenge.
func TestTwoFactorStep_NoIntendedURL(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	cl.Get("/search?q=x").RedirectsTo(tfaChallenge)
	if got := cl.Session().IntendedURL(); got != "" {
		t.Errorf("intended URL %q stored", got)
	}
	cl.Get(tfaChallenge).Status(200)
	m, ok := a.Mail().Last()
	if !ok {
		t.Fatal("no code mailed")
	}
	code := regexp.MustCompile(`inline-block;">(\d{6})</p>`).FindStringSubmatch(m.HTML)
	if code == nil {
		t.Fatalf("no code in %s", m.HTML)
	}
	cl.Post(tfaChallenge, url.Values{"code": {code[1]}}).RedirectsTo("/")
	tfaPassed(t, cl)
}

// TestTwoFactorChallenge_GuestGoesToLogin: the challenge rows are Auth
// level.
func TestTwoFactorChallenge_GuestGoesToLogin(t *testing.T) {
	a := testkit.New(t)
	cl := client(t, a)
	cl.Get(tfaChallenge).RedirectsTo("/login")
	cl.Post(tfaChallenge, url.Values{"code": {"123456"}}).RedirectsTo("/login")
	cl.Post("/two-factor/resend", nil).RedirectsTo("/login")
}

// TestTwoFactorChallenge_SuccessClearsTheAttempts: passing the challenge
// clears its count (clearRateLimit), so after four failures and a success
// a new session gets its own five attempts.
func TestTwoFactorChallenge_SuccessClearsTheAttempts(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	for range 4 {
		cl.Post(tfaChallenge, url.Values{"code": {"000000"}}).SessionHasErrors("default", "code")
	}
	cl.Post(tfaChallenge, url.Values{"code": {tfaIssue(t, a, u)}}).RedirectsTo("/")
	tfaPassed(t, cl)
	next := tfaPending(t, a, u)
	for i := range 5 {
		next.Post(tfaChallenge, url.Values{"code": {"000000"}}).SessionHasErrors("default", "code")
		if got := tfaCodeError(next); got != "The provided code is invalid." {
			t.Fatalf("attempt %d after the success: error %q", i+1, got)
		}
	}
}

// TestTwoFactorChallenge_SuccessGoesToTheIntendedURL: the challenge ends
// with redirect()->intended('/'), so an intended URL still in the session
// (here stored by the auth step for a guest) is where it lands, once.
func TestTwoFactorChallenge_SuccessGoesToTheIntendedURL(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := client(t, a)
	// A query string keeps the intended URL apart from the "/" default.
	cl.Get("/?x=1").RedirectsTo("/login")
	cl.ActingAs(u, testkit.PendingTwoFactor())
	if got := cl.Session().IntendedURL(); got == "" {
		t.Fatal("no intended URL stored for the guest")
	}
	cl.Post(tfaChallenge, url.Values{"code": {tfaIssue(t, a, u)}}).RedirectsTo("/?x=1")
	if got := cl.Session().IntendedURL(); got != "" {
		t.Errorf("intended URL %q not pulled", got)
	}
}

// TestTwoFactorChallenge_LimitedAttemptSpendsNothing: the limiter is
// checked before any code is (isRateLimited first in PHP; reserved first
// in Go, D18), so a refused attempt with a valid recovery code leaves that
// code unspent.
func TestTwoFactorChallenge_LimitedAttemptSpendsNothing(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail, testkit.RecoveryCodes("ABCDE-12345"))
	cl := tfaPending(t, a, u)
	for range 5 {
		cl.Post(tfaChallenge, url.Values{"code": {"000000"}})
	}
	cl.Post(tfaChallenge, url.Values{"code": {"ABCDE-12345"}, "recovery": {"1"}}).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); got != "Too many attempts. Please wait before trying again." {
		t.Errorf("error %q", got)
	}
	a.Clock().Advance(10*time.Minute + time.Second)
	cl.Post(tfaChallenge, url.Values{"code": {"ABCDE-12345"}, "recovery": {"1"}}).RedirectsTo("/")
	tfaPassed(t, cl)
}

// TestTwoFactorChallenge_StaleSaveKeepsThePass: a request on the same
// session that loaded it before the challenge passed (the losing parallel
// submit of D56, a slow GET of the challenge page) and saves after the pass
// leaves the session passed (D58), so the spent code is not lost.
func TestTwoFactorChallenge_StaleSaveKeepsThePass(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	stale, err := a.Sessions().Load(context.Background(), cl.Request(http.MethodGet, tfaChallenge, nil))
	if err != nil {
		t.Fatal(err)
	}
	if stale.TwoFactorOK {
		t.Fatal("the session passed before the code was sent")
	}
	cl.Post(tfaChallenge, url.Values{"code": {tfaIssue(t, a, u)}}).RedirectsTo("/")
	if err := a.Sessions().Commit(context.Background(), httptest.NewRecorder(), stale, false); err != nil {
		t.Fatal(err)
	}
	tfaPassed(t, cl)
	cl.Get(tfaChallenge).RedirectsTo("/")
	cl.Get("/").Status(200)
}
