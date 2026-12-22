package parity

import (
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The mail about a logged error. A code mail the server refuses is the
// error both apps meet the same way; their messages for it differ, so the
// mails are compared by what they share.

const codeNotSent = "The code could not be sent."

// refusedCode starts an app in which bea's two-factor mail is refused, and
// returns a client at the challenge.
func refusedCode(t *testing.T, o harness.Options, users ...harness.User) (*harness.Instance, *harness.Client) {
	t.Helper()
	o.ErrorsExpected = true
	app := harness.New(t, o)
	for _, u := range users {
		app.CreateUser(u)
	}
	app.CreateUser(harness.User{Email: "bea@example.test", Password: "correct-horse", TwoFactor: "email"})
	app.Mail.RejectRecipient("bea@example.test")
	c := app.NewClient(t)
	wantRedirect(t, c.Login("bea@example.test", "correct-horse"), "/")
	return app, c
}

func loadChallenge(t *testing.T, c *harness.Client) {
	t.Helper()
	page := c.Get("/two-factor/challenge")
	wantStatus(t, page, 200)
	wantText(t, page, codeNotSent)
}

// errorMail waits for the error mail to rcpt and checks what both apps'
// say: it names the reply's code and not the refused address.
func errorMail(t *testing.T, app *harness.Instance, rcpt string) {
	t.Helper()
	m, ok := app.Mail.WaitFor(rcpt, 10*time.Second)
	if !ok {
		t.Fatalf("no error mail to %s", rcpt)
	}
	if len(m.To) != 1 || !strings.HasPrefix(m.Subject, "[Klog] Error: ") {
		t.Errorf("to %v, subject %q", m.To, m.Subject)
	}
	text := m.Text()
	for _, want := range []string{"If you are not the owner of Klog", "Error in Klog", "Time:", "Message:", "Stack Trace:", "550"} {
		if !strings.Contains(text, want) {
			t.Errorf("the mail lacks %q:\n%.2000s", want, text)
		}
	}
	for _, leak := range []string{"bea@example.test", "no such user"} {
		if strings.Contains(m.Subject+m.Body, leak) {
			t.Errorf("the mail holds %q:\n%.2000s", leak, text)
		}
	}
}

// onlyMails waits a moment for a mail that should not come.
func onlyMails(t *testing.T, app *harness.Instance, n int) {
	t.Helper()
	time.Sleep(500 * time.Millisecond)
	if got := app.Mail.Count(); got != n {
		t.Errorf("%d mails, want %d", got, n)
	}
}

func TestErrorMail_FailedCodeMail(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	app, c := refusedCode(t, harness.Options{})
	loadChallenge(t, c)
	errorMail(t, app, harness.MaintainerEmail)
	// The same failure within 15 minutes is not mailed again.
	loadChallenge(t, c)
	onlyMails(t, app, 1)
}

func TestErrorMail_FallsBackToTheFirstUser(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	app, c := refusedCode(t, harness.Options{Env: map[string]string{"MAINTAINER_EMAIL": ""}},
		harness.User{Email: "ana@example.test", Password: "correct-horse"})
	loadChallenge(t, c)
	errorMail(t, app, "ana@example.test")
	// Go saves it just after the server takes the mail.
	const query = `SELECT value FROM app_settings WHERE key = 'maintainer_email_autodiscovered'`
	got := ""
	for wait := time.Now().Add(5 * time.Second); got == "" && time.Now().Before(wait); time.Sleep(20 * time.Millisecond) {
		got = strings.TrimSpace(app.SQL(query))
	}
	if got != "ana@example.test" {
		t.Errorf("discovered %q", got)
	}
}

func TestErrorMail_StoredMaintainerWins(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	app, c := refusedCode(t, harness.Options{})
	app.SQL(`INSERT INTO app_settings (key, value, created_at, updated_at)
VALUES ('maintainer_email', 'stored@example.test', '2026-01-01 00:00:00', '2026-01-01 00:00:00')`)
	loadChallenge(t, c)
	errorMail(t, app, "stored@example.test")
	onlyMails(t, app, 1)
}
