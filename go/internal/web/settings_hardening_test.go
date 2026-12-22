package web_test

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/Settings/SettingsHardeningTest.php. The settings
// routes' own tests come with those routes.

func TestSettingsHardening_KeepsTheRecoveryCodeFormWhenTheCodeCannotBeMailed(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail, testkit.RecoveryCodes("AAAAA-BBBBB"))
	a.Mail().OnSend(func(mail.Message) error { return errors.New("SMTP outage") })
	cl := tfaPending(t, a, u)

	const text = "The code could not be sent. Use a recovery code, or try Resend code."
	page := cl.Get(tfaChallenge).Status(200).Contains(text).Contains("Use a recovery code").Contains("Resend code")
	// The script puts the same sentence back after "Use verification code".
	if !strings.Contains(string(page.Body), "'"+text+"';") {
		t.Error("the script does not restore the sentence")
	}
	if strings.Contains(page.Text(), "A verification code has been sent") {
		t.Error("the page also says a code was sent")
	}
	cl.Post("/two-factor/resend", nil).SessionHasErrors("default", "code")
	if got := tfaCodeError(cl); got != "The code could not be sent. Use a recovery code, or try again later." {
		t.Errorf("error %q", got)
	}
	if _, ok := cl.Session().Flashed("status"); ok {
		t.Error("a status is flashed beside the error")
	}
	if !strings.Contains(a.Logs(), "SMTP outage") {
		t.Error("the send failure is not logged")
	}
	cl.Post(tfaChallenge, url.Values{"code": {"aaaaa-bbbbb"}, "recovery": {"1"}}).RedirectsTo("/")
	tfaPassed(t, cl)
}

// Only a failed send is survived: a code that cannot be issued is a 500, as
// in PHP, whose try covers the send alone.
func TestTwoFactorChallenge_CodeThatCannotBeIssued(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `CREATE TRIGGER refuse BEFORE INSERT ON kv WHEN NEW.key LIKE 'two_factor_code:%'
BEGIN SELECT RAISE(FAIL, 'no code'); END`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cl.Get(tfaChallenge).Status(500)
	cl.Post("/two-factor/resend", nil).Status(500)
}
