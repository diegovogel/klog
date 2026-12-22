package parity

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// Phase 4 flows beyond the first auth files: the login and challenge
// throttles, the remembered device, resending the code, demo login, the
// JSON answers of the auth steps, the intended URL, the invite 404s, and
// the stored hashes of D52.

const (
	msgChallengeLocked = "Too many attempts. Please wait before trying again."
	msgInvalidCode     = "The provided code is invalid."
	msgCodeResent      = "A new code has been sent to your email."
	challengePath      = "/two-factor/challenge"
)

var loginLockoutRE = regexp.MustCompile(`Too many login attempts\. Please try again in (\d+) seconds\.`)

// wantLockout fails unless page shows auth.throttle with a wait inside the
// minute the fifth failure opened.
func wantLockout(t *testing.T, page *harness.Response) {
	t.Helper()
	m := loginLockoutRE.FindStringSubmatch(page.Text())
	if m == nil {
		t.Fatalf("no lockout message on the page\n%.600s", page.Text())
	}
	if n, _ := strconv.Atoi(m[1]); n < 1 || n > 60 {
		t.Errorf("lockout of %d seconds, want 1 to 60", n)
	}
}

// responseCookie is the cookie named name that r sets or forgets, or nil.
func responseCookie(r *harness.Response, name string) *http.Cookie {
	for _, ck := range (&http.Response{Header: r.Header}).Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func wantForgotten(t *testing.T, step string, r *harness.Response, name string) {
	t.Helper()
	if ck := responseCookie(r, name); ck == nil || ck.MaxAge >= 0 {
		t.Errorf("%s: %s is not forgotten (%v)", step, name, ck)
	}
}

// jsonMessage is the "message" of a JSON answer.
func jsonMessage(t *testing.T, r *harness.Response) string {
	t.Helper()
	var body struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(r.Body), &body); err != nil {
		t.Fatalf("not a JSON body: %v\n%.300s", err, r.Body)
	}
	return body.Message
}

// waitMail waits until the sink holds n messages and fails if it holds
// another number.
func waitMail(t *testing.T, app *harness.Instance, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for app.Mail.Count() < n && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := app.Mail.Count(); got != n {
		t.Fatalf("%d mails, want %d", got, n)
	}
}

// LoginRequest::ensureIsNotRateLimited: five failures per email and IP lock
// the key for the rest of the minute, even for the right password; the key
// folds the email's case, and another email from the same IP is its own
// key.
func TestAuth_LoginLockout(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	c := app.NewClient(t)

	for range 5 {
		r := c.Login("ana@example.test", "wrong")
		wantRedirect(t, r, "/login")
		wantText(t, c.Follow(r), msgAuthFailed)
	}
	for _, try := range [][2]string{{"ana@example.test", "wrong"}, {"ana@example.test", "correct-horse"}, {"ANA@example.test", "correct-horse"}} {
		r := c.Login(try[0], try[1])
		wantRedirect(t, r, "/login")
		wantLockout(t, c.Follow(r))
	}
	wantRedirect(t, c.Get(signedInProbe), "/login") // the right password did not sign in

	r := c.Login("bob@example.test", "wrong")
	wantRedirect(t, r, "/login")
	wantText(t, c.Follow(r), msgAuthFailed)
}

// A successful login clears the key (RateLimiter::clear): five more
// failures before the lockout.
func TestAuth_LoginSuccessClearsLockout(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	c := app.NewClient(t)
	for range 4 {
		wantRedirect(t, c.Login("ana@example.test", "wrong"), "/login")
	}
	wantRedirect(t, c.Login("ana@example.test", "correct-horse"), "/")

	other := app.NewClient(t)
	for range 5 {
		r := other.Login("ana@example.test", "wrong")
		wantRedirect(t, r, "/login")
		wantText(t, other.Follow(r), msgAuthFailed)
	}
	r := other.Login("ana@example.test", "wrong")
	wantRedirect(t, r, "/login")
	wantLockout(t, other.Follow(r))
}

// TwoFactorService's limiter: five wrong codes per user in ten minutes,
// then the sixth attempt, and the right code, are refused.
func TestAuth_ChallengeLockout(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")

	token := c.Get(challengePath).Token(t)
	for range 5 {
		r := c.Post(challengePath, url.Values{"_token": {token}, "code": {"wrong"}})
		wantRedirect(t, r, challengePath)
		page := c.Follow(r)
		wantText(t, page, msgInvalidCode)
		token = page.Token(t)
	}
	msg, ok := app.Mail.WaitFor("bea@example.test", 5*time.Second)
	if !ok {
		t.Fatal("no 2FA mail arrived in the sink")
	}
	for _, code := range []string{"wrong", mailedCode(t, msg)} {
		r := c.Post(challengePath, url.Values{"_token": {token}, "code": {code}})
		wantRedirect(t, r, challengePath)
		page := c.Follow(r)
		wantText(t, page, msgChallengeLocked)
		token = page.Token(t)
	}
}

// The remembered device (TwoFactorService::generateRememberToken): a
// challenge passed with remember set stores one device row (the SHA-256 hex
// of the token) and sets two_factor_remember for the admin's
// two_factor_remember_days; logout and the user-active kick forget the
// cookie and keep the row.
func TestAuth_RememberedDeviceCookie(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email",
		RecoveryCodes: []string{"ABCDE-12345", "FGHIJ-67890"}})
	app.SQL(`INSERT INTO app_settings (key, value, created_at, updated_at)
VALUES ('two_factor_remember_days', '5', '2020-01-01 00:00:00', '2020-01-01 00:00:00')`)

	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	token := c.Get(challengePath).Token(t)
	r := c.Post(challengePath, url.Values{"_token": {token}, "code": {"fghij-67890"}, "recovery": {"1"}, "remember": {"1"}})
	wantRedirect(t, r, "/")
	ck := responseCookie(r, "two_factor_remember")
	// Symfony prints Max-Age as the expiry minus the current second, so a
	// response built across a second boundary says one second less.
	if want := 5 * 24 * 60 * 60; ck == nil || ck.MaxAge < want-1 || ck.MaxAge > want || len(ck.Value) == 0 {
		t.Fatalf("two_factor_remember: %v, want Max-Age %d (or one less)", ck, want)
	}
	devices := fmt.Sprintf("SELECT count(*), max(length(token_hash)), max(last_used_at IS NULL) FROM two_factor_remembered_devices WHERE user_id = %d", id)
	if got := app.SQL(devices); got != "1|64|1" {
		t.Errorf("devices after the challenge: %s, want 1|64|1", got)
	}

	r = c.Post("/logout", url.Values{"_token": {token}})
	wantRedirect(t, r, "/login")
	wantForgotten(t, "logout", r, "two_factor_remember")
	if got := app.SQL(devices); got != "1|64|1" {
		t.Errorf("devices after logout: %s, want the row kept", got)
	}

	kicked := app.NewClient(t)
	wantRedirect(t, kicked.Login("bea@example.test", "correct-horse"), "/")
	app.SQL(fmt.Sprintf("UPDATE users SET session_epoch = session_epoch + 1 WHERE id = %d", id))
	r = kicked.Get(challengePath)
	wantRedirect(t, r, "/login")
	wantForgotten(t, "kick", r, "two_factor_remember")
}

// With its two_factor_remember cookie, a new session of the same user skips
// the challenge (EnsureTwoFactorChallenge), and the device row's
// last_used_at is written. It ends on GET /, which phase 5 builds.
func TestAuth_RememberedDeviceSkipsTheChallenge(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email",
		RecoveryCodes: []string{"ABCDE-12345"}})
	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	r := c.Submit(challengePath, http.MethodPost, challengePath, url.Values{"code": {"abcde-12345"}, "recovery": {"1"}, "remember": {"1"}})
	wantRedirect(t, r, "/")
	device := responseCookie(r, "two_factor_remember")
	if device == nil {
		t.Fatal("no two_factor_remember cookie")
	}

	other := app.NewClient(t)
	wantRedirect(t, other.Login("bea@example.test", "correct-horse"), "/")
	wantRedirect(t, other.Get("/"), challengePath)
	wantStatus(t, getWithCookie(t, app, other, "/", device), 200)
	if got := app.SQL(fmt.Sprintf("SELECT last_used_at IS NOT NULL FROM two_factor_remembered_devices WHERE user_id = %d", id)); got != "1" {
		t.Errorf("last_used_at written: %s", got)
	}
}

// TwoFactorChallengeController::resend under throttle:5: each request mails
// a new code and goes back with the status, counting down
// X-RateLimit-Remaining; the sixth is a 429 with Retry-After.
func TestAuth_ResendCode(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	token := c.Get(challengePath).Token(t) // mails the first code
	waitMail(t, app, 1)

	resend := func() *harness.Response {
		return send(t, app, c, call{method: http.MethodPost, path: "/two-factor/resend", form: url.Values{"_token": {token}},
			header: map[string]string{"Referer": app.BaseURL + challengePath}})
	}
	for i := range 5 {
		r := resend()
		wantRedirect(t, r, challengePath)
		wantHeader(t, r, "X-RateLimit-Limit", "5")
		wantHeader(t, r, "X-RateLimit-Remaining", strconv.Itoa(4-i))
	}
	waitMail(t, app, 6)
	wantText(t, c.Get(challengePath), msgCodeResent) // and that load mails a code
	waitMail(t, app, 7)
	r := resend()
	wantStatus(t, r, http.StatusTooManyRequests)
	if n, err := strconv.Atoi(r.Header.Get("Retry-After")); err != nil || n < 1 || n > 60 {
		t.Errorf("Retry-After = %q, want the rest of the minute", r.Header.Get("Retry-After"))
	}
	waitMail(t, app, 7)
}

// A code that cannot be mailed does not take the challenge page with it: the
// page and the resend say so, and a recovery code still signs the user in.
func TestAuth_ChallengeWithMailDown(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	// Both apps log each failed send.
	app := harness.New(t, harness.Options{ErrorsExpected: true})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email",
		RecoveryCodes: []string{"ABCDE-12345"}})
	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	app.Mail.Refuse()

	page := c.Get(challengePath)
	wantStatus(t, page, 200)
	wantText(t, page, "The code could not be sent. Use a recovery code, or try Resend code.")
	token := page.Token(t)
	wantRedirect(t, send(t, app, c, call{method: http.MethodPost, path: "/two-factor/resend", form: url.Values{"_token": {token}},
		header: map[string]string{"Referer": app.BaseURL + challengePath}}), challengePath)
	wantText(t, c.Get(challengePath), "The code could not be sent. Use a recovery code, or try again later.")
	wantRedirect(t, c.Post(challengePath, url.Values{"_token": {token}, "code": {"abcde-12345"}, "recovery": {"1"}}), "/")
	wantRedirect(t, c.Get(challengePath), "/") // passed
}

// DemoLoginController: without the active demo account the login page has
// no demo panel and a demo login is a 503 (its message in JSON only); with
// it, the panel shows the account and a demo login signs in without a
// remember cookie. throttle:10 is per IP. A demo instance starts with the
// account, so it is deactivated to take it away.
func TestAuth_DemoLogin(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{Demo: true,
		Env: map[string]string{"DEMO_EMAIL": "demo@example.test", "DEMO_PASSWORD": "demo1234"}})
	posts := 0
	demoLogin := func(c *harness.Client, accept string) *harness.Response {
		posts++
		return send(t, app, c, call{method: http.MethodPost, path: "/demo/login", form: url.Values{"_token": {c.Token("/login")}},
			header: map[string]string{"Accept": accept}})
	}

	c := app.NewClient(t)
	app.SQL("UPDATE users SET deactivated_at = '2026-01-01 00:00:00' WHERE email = 'demo@example.test'")
	wantNoText(t, c.Get("/login"), "Enter demo")
	wantStatus(t, demoLogin(c, acceptHTML), http.StatusServiceUnavailable)
	r := demoLogin(c, acceptJSON)
	wantStatus(t, r, http.StatusServiceUnavailable)
	if m := jsonMessage(t, r); m != "Demo account is not available." {
		t.Errorf("JSON 503 message %q", m)
	}

	app.SQL("UPDATE users SET deactivated_at = NULL WHERE email = 'demo@example.test'")
	page := c.Get("/login")
	wantText(t, page, "Enter demo")
	if !strings.Contains(page.Body, `value="demo@example.test"`) {
		t.Errorf("the login form is not prefilled with the demo account:\n%.600s", page.Text())
	}
	r = demoLogin(c, acceptHTML)
	wantRedirect(t, r, "/")
	wantNoRememberCookie(t, "demo login", r)
	wantRedirect(t, c.Get(signedInProbe), "/") // signed in, no 2FA

	for posts < 10 {
		wantRedirect(t, demoLogin(app.NewClient(t), acceptHTML), "/")
	}
	wantStatus(t, demoLogin(app.NewClient(t), acceptHTML), http.StatusTooManyRequests)
	// The password form is not under the demo throttle.
	wantRedirect(t, app.NewClient(t).Login("demo@example.test", "demo1234"), "/")
}

// The JSON branches of the auth steps: a guest is 401 Unauthenticated, a
// failed login is a 422 on email, and a kicked session still gets the
// redirect, with two_factor_remember forgotten.
func TestAuth_JSONAnswers(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	asJSON := map[string]string{"Accept": acceptJSON}

	g := app.NewClient(t)
	r := send(t, app, g, call{method: http.MethodGet, path: challengePath, header: asJSON})
	wantStatus(t, r, http.StatusUnauthorized)
	if m := jsonMessage(t, r); m != "Unauthenticated." {
		t.Errorf("guest JSON message %q", m)
	}
	r = send(t, app, g, call{method: http.MethodPost, path: "/login", header: asJSON,
		form: url.Values{"_token": {g.Token("/login")}, "email": {"bea@example.test"}, "password": {"wrong"}}})
	wantStatus(t, r, http.StatusUnprocessableEntity)
	var failure struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(r.Body), &failure); err != nil || len(failure.Errors) != 1 ||
		len(failure.Errors["email"]) != 1 || failure.Errors["email"][0] != msgAuthFailed {
		t.Errorf("JSON login failure body: %s (%v)", r.Body, err)
	}

	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	app.SQL(fmt.Sprintf("UPDATE users SET session_epoch = session_epoch + 1 WHERE id = %d", id))
	r = send(t, app, c, call{method: http.MethodGet, path: challengePath, header: asJSON})
	wantRedirect(t, r, "/login")
	wantForgotten(t, "JSON kick", r, "two_factor_remember")
}

// redirect()->intended: the URL a guest was sent away from, query
// included, is where the login goes.
func TestAuth_LoginGoesToTheIntendedURL(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	c := app.NewClient(t)
	wantRedirect(t, c.Get(challengePath+"?x=1"), "/login")
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), challengePath+"?x=1")
}

// InviteController's findUsable: an expired invite is a 404 to show and to
// accept, and the token is matched exactly (BINARY).
func TestAuth_InviteNotFound(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Name: "Invited", Email: "new@example.test", Password: "stub-password-nobody-knows"})
	expired := strings.Repeat("e", 64)
	app.SQL(fmt.Sprintf(`INSERT INTO user_invites (user_id, token, expires_at, created_at, updated_at)
VALUES (%d, '%s', datetime('now', '-1 minute'), '2020-01-01 00:00:00', '2020-01-01 00:00:00')`, id, expired))
	c := app.NewClient(t)
	wantStatus(t, c.Get("/invites/"+expired), 404)
	r := c.Submit("/login", http.MethodPost, "/invites/"+expired, url.Values{
		"name": {"X"}, "password": {"brand-new-pass"}, "password_confirmation": {"brand-new-pass"}})
	wantStatus(t, r, 404)

	live := strings.Repeat("k", 63) + "K"
	app.SQL(fmt.Sprintf("UPDATE user_invites SET token = '%s', expires_at = datetime('now', '+1 day') WHERE user_id = %d", live, id))
	wantStatus(t, c.Get("/invites/"+strings.ToLower(live)), 404)
	wantStatus(t, c.Get("/invites/"+live), 200)
	if got := app.SQL(fmt.Sprintf("SELECT accepted_at IS NULL FROM user_invites WHERE user_id = %d", id)); got != "1" {
		t.Errorf("the refused accept touched the invite: accepted_at IS NULL = %s", got)
	}
}

// D52 (planned difference): a stored hash that password_get_info does not
// call bcrypt. PHP's Hash::check throws, so the login is a 500 on PHP; Go
// compares as password_verify does, so a $2a$ or $2b$ hash of the right
// password signs in (and is rehashed to $2y$), and a value that is no
// bcrypt hash is a wrong password.
func TestAuth_D52_NonPHPBcryptHashes(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	target, err := harness.Target()
	if err != nil {
		t.Fatal(err)
	}
	app := harness.New(t, harness.Options{ErrorsExpected: target == harness.TargetPHP})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	y := app.SQL(fmt.Sprintf("SELECT password FROM users WHERE id = %d", id))
	if !strings.HasPrefix(y, "$2y$") {
		t.Fatalf("fixture hash %q", y)
	}
	for _, stored := range []string{"$2a$" + y[4:], "$2b$" + y[4:], "not-a-bcrypt-hash"} {
		app.SQL(fmt.Sprintf("UPDATE users SET password = '%s' WHERE id = %d", stored, id))
		r := app.NewClient(t).Login("ana@example.test", "correct-horse")
		switch {
		case target == harness.TargetPHP:
			wantStatus(t, r, http.StatusInternalServerError)
		case strings.HasPrefix(stored, "$2"):
			wantRedirect(t, r, "/")
			if got := app.SQL(fmt.Sprintf("SELECT substr(password, 1, 4) FROM users WHERE id = %d", id)); got != "$2y$" {
				t.Errorf("%s: stored prefix after login %s, want the $2y$ rehash", stored[:4], got)
			}
		default:
			wantRedirect(t, r, "/login")
		}
	}
}
