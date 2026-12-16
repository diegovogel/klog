package testkit

import (
	"context"
	"fmt"
	"testing"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/mail"
)

// errorsTB counts Errorf calls instead of failing the test.
type errorsTB struct {
	testing.TB
	errs []string
}

func (e *errorsTB) Errorf(format string, args ...any) {
	e.errs = append(e.errs, fmt.Sprintf(format, args...))
}

func clearScan(a *App) {
	a.scan.mu.Lock()
	defer a.scan.mu.Unlock()
	a.scan.values = nil
}

// TestScan_FindsSecretsInLogValues: a sensitive value in any string of a
// record fails the test, KLOG_SECRET always counts, a redacted attribute
// or an attribute name does not, and the log mail transport's record is
// skipped only while KLOG_MAIL_TRANSPORT is log.
func TestScan_FindsSecretsInLogValues(t *testing.T) {
	for _, c := range []struct {
		name      string
		transport string
		want      int
	}{
		{"log transport", "log", 2},
		{"smtp transport", "smtp", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := New(t, WithConfig(func(cfg *config.Config) { cfg.Mail.Transport = c.transport }))
			a.Sensitive("hunter2-password", "0")
			a.Logger.Info("x", "note", "the hunter2-password leaked")
			a.Logger.Info("y", "password", "hunter2-password")
			a.Logger.Info("z", "hunter2-password", 1)
			a.Logger.Info("s", "v", Secret)
			a.Logger.Info("short", "v", "0")
			if err := mail.NewLog(a.Logger, nil).Send(context.Background(), mail.Message{
				To: mail.Address{Email: "to@example.test"}, HTML: "code hunter2-password",
			}); err != nil {
				t.Fatal(err)
			}
			rec := &errorsTB{TB: t}
			a.scanLogs(rec)
			if len(rec.errs) != c.want {
				t.Errorf("%d findings, want %d: %q", len(rec.errs), c.want, rec.errs)
			}
			clearScan(a)
		})
	}
}

// TestScan_ClientCookiesAndTokensAreSensitive: the client marks the
// session cookie, the two remember cookies and the CSRF token it holds.
func TestScan_ClientCookiesAndTokensAreSensitive(t *testing.T) {
	a := New(t)
	cl := a.Client(t)
	token := cl.Token()
	id, _ := cl.Cookie("klog_session")
	cl.SetCookie("klog_remember", "1|remember-mac")
	cl.SetCookie("two_factor_remember", "device-token")
	a.Logger.Info("x", "v", token+" "+id, "w", "1|remember-mac device-token")
	rec := &errorsTB{TB: t}
	a.scanLogs(rec)
	if len(rec.errs) != 4 {
		t.Errorf("%d findings, want one for each value: %q", len(rec.errs), rec.errs)
	}
	clearScan(a)
}
