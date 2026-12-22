package parity

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

const msgAuthFailed = "These credentials do not match our records."

func TestAuth_WrongPasswordShowsGenericFailure(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	c := app.NewClient(t)

	r := c.Login("ana@example.test", "wrong")
	wantRedirect(t, r, "/login")
	page := c.Follow(r)
	wantStatus(t, page, 200)
	wantText(t, page, msgAuthFailed)

	// An unknown address gets the same message: no account enumeration.
	page = c.Follow(c.Login("nobody@example.test", "wrong"))
	wantText(t, page, msgAuthFailed)

	wantRedirect(t, c.Get("/"), "/login") // still signed out
}

// tests/Feature/ExampleTest.php: "the application returns a successful
// response for authenticated users". It ends on GET /, which phase 5 builds.
func TestAuth_SignedInUserGetsHome(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	c := app.NewClient(t)
	hash := app.SQL("SELECT password FROM users")

	wantRedirect(t, c.Login("ana@example.test", "correct-horse"), "/")
	wantStatus(t, c.Get("/"), 200)
	wantRedirect(t, c.Get("/login"), "/") // guests only

	// Fixtures hash at the cost both apps are configured with, so the
	// rehash on login leaves the row alone on either target.
	if got := app.SQL("SELECT password FROM users"); got != hash {
		t.Errorf("login rehashed the fixture password: %s became %s", hash, got)
	}
}

// The logout form's token comes from the challenge page, the one signed-in
// page phase 4 builds (/settings is phase 9), so the user has 2FA: logout
// works at the challenge, before 2FA is passed.
func TestAuth_LogoutEndsTheSession(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse", TwoFactor: "email"})
	c := app.NewClient(t)
	wantRedirect(t, c.Login("ana@example.test", "correct-horse"), "/")

	wantRedirect(t, c.Submit(signedInProbe, http.MethodPost, "/logout", nil), "/login")
	wantRedirect(t, c.Get("/"), "/login")
	wantStatus(t, c.Get("/login"), 200)
}

func TestAuth_PostWithoutCSRFTokenIsRefused(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	c := app.NewClient(t)
	c.Get("/login") // a session exists; only the token is missing

	r := c.Post("/login", url.Values{"email": {"ana@example.test"}, "password": {"correct-horse"}})
	wantStatus(t, r, 419)
	wantRedirect(t, c.Get("/"), "/login") // and the right password did not sign in

	r = c.Post("/login", url.Values{"_token": {"not-the-token"}, "email": {"ana@example.test"}, "password": {"correct-horse"}})
	wantStatus(t, r, 419)
}

var codeRE = regexp.MustCompile(`\b\d{6}\b`)

func mailedCode(t *testing.T, msg harness.Message) string {
	t.Helper()
	code := codeRE.FindString(msg.Text())
	if code == "" {
		t.Fatalf("no 6-digit code in the mail body:\n%s", msg.Body)
	}
	return code
}

func TestAuth_EmailTwoFactorCode(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	c := app.NewClient(t)

	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	wantRedirect(t, c.Get("/"), "/two-factor/challenge")
	if n := app.Mail.Count(); n != 0 {
		t.Fatalf("%d mails before the challenge page was opened", n)
	}
	// Every load of the challenge page mails a new code (D16), so load it
	// once and keep its token.
	challenge := c.Get("/two-factor/challenge")
	wantStatus(t, challenge, 200)
	wantText(t, challenge, "A verification code has been sent to your email.")
	token := challenge.Token(t)

	msg, ok := app.Mail.WaitFor("bea@example.test", 5*time.Second)
	if !ok {
		t.Fatal("no 2FA mail arrived in the sink")
	}
	if msg.Subject != "Klog \u2014 Your verification code" {
		t.Errorf("subject = %q", msg.Subject)
	}
	code := mailedCode(t, msg)

	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	wantRedirect(t, c.Post("/two-factor/challenge", url.Values{"_token": {token}, "code": {wrong}}), "/two-factor/challenge")
	wantRedirect(t, c.Get("/"), "/two-factor/challenge")

	// The wrong code did not consume the real one. Passed: the challenge
	// page now sends the user home (GET / itself is phase 5).
	wantRedirect(t, c.Post("/two-factor/challenge", url.Values{"_token": {token}, "code": {code}}), "/")
	wantRedirect(t, c.Get(signedInProbe), "/")
}

func TestAuth_RecoveryCodePassesTwoFactorOnce(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email",
		RecoveryCodes: []string{"ABCDE-12345", "FGHIJ-67890"}})
	form := url.Values{"code": {"abcde-12345"}, "recovery": {"1"}}
	const challenge = "/two-factor/challenge"

	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	wantRedirect(t, c.Submit(challenge, http.MethodPost, challenge, form), "/")
	wantRedirect(t, c.Get(challenge), "/") // passed (GET / itself is phase 5)

	// Single use: a second browser cannot spend it again.
	c2 := app.NewClient(t)
	wantRedirect(t, c2.Login("bea@example.test", "correct-horse"), "/")
	wantRedirect(t, c2.Submit(challenge, http.MethodPost, challenge, form), challenge)
	if !strings.Contains(c2.Get(challenge).Body, "document.getElementById('toggle-recovery').click();") {
		t.Error("the form is not in recovery mode after a refused recovery code")
	}
	wantRedirect(t, c2.Get("/"), "/two-factor/challenge")
}
