package web_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/ncruces/go-sqlite3"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// Which of a request's failures are mailed (architecture 10).

func mailingApp(t *testing.T, opts ...testkit.Option) *testkit.App {
	t.Helper()
	return testkit.New(t, append([]testkit.Option{testkit.WithEnv("KLOG_MAINTAINER_EMAIL=admin@example.com")}, opts...)...)
}

// A mailer that cannot be used fails the code mail and then the mail about
// that, and the page is still answered.
func TestEmailLogHandler_EmailLogHandler_AMailerThatCannotBeUsed_DoesNotFailTheRequestWhoseErrorItWasSending(t *testing.T) {
	a := mailingApp(t, testkit.WithRealMail(),
		testkit.WithEnv("KLOG_MAIL_TRANSPORT=smtp", "KLOG_SMTP_HOST=127.0.0.1", "KLOG_SMTP_PORT=1", "KLOG_MAIL_FROM=klog@example.com"),
		testkit.WithConfig(func(c *config.Config) { c.Mail.From = "not-an-address" }))
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	cl.Get(tfaChallenge).Status(http.StatusOK).Contains("The code could not be sent.")
	a.DrainErrorMail(t)
	logs := a.Logs()
	if !strings.Contains(logs, "Klog could not send an error email: ") || !strings.Contains(logs, "not-an-address") {
		t.Errorf("why neither mail left is not in the log:\n%s", logs)
	}
}

func TestErrorMail_ServerErrorIsMailed(t *testing.T) {
	a := mailingApp(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `CREATE TRIGGER refuse BEFORE INSERT ON kv WHEN NEW.key LIKE 'two_factor_code:%'
BEGIN SELECT RAISE(FAIL, 'no code today'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cl.Get(tfaChallenge).Status(http.StatusInternalServerError)
	mails := a.ErrorMails(t)
	if len(mails) != 1 || !strings.Contains(mails[0].Subject, "no code today") {
		t.Errorf("mails %+v", mails)
	}
}

// A page the app refuses is not an error.
func TestErrorMail_HTTPErrorIsNotMailed(t *testing.T) {
	a := mailingApp(t)
	cl := testkit.NewClient(t, a, server(t, a))
	cl.Get("/no-such-page").Status(http.StatusNotFound)
	if mails := a.ErrorMails(t); len(mails) != 0 {
		t.Errorf("mails %+v", mails)
	}
}

// goneWriter is the connection of a client that left: it takes no bytes.
type goneWriter struct{ *httptest.ResponseRecorder }

func (goneWriter) Write([]byte) (int, error) { return 0, errors.New("write: broken pipe") }

func TestErrorMail_ClientGoneIsNotMailed(t *testing.T) {
	a := mailingApp(t)
	srv := server(t, a)
	srv.ServeHTTP(goneWriter{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "http://localhost/login", nil))
	if mails := a.ErrorMails(t); len(mails) != 0 {
		t.Errorf("mails %+v", mails)
	}
	logs := a.Logs()
	if !strings.Contains(logs, `"level":"WARN"`) || !strings.Contains(logs, "write: broken pipe") || strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("logs:\n%s", logs)
	}
}

// D130: what a client's leaving or a shutdown's cut caused is a warning, in
// either form the database gives it. The same failures of a request still
// there, and others of one that is gone, are errors.
func TestErrorMail_CutRequestLevels(t *testing.T) {
	a := mailingApp(t)
	srv := server(t, a)
	gone, leave := context.WithCancel(context.Background())
	leave()
	canceled := fmt.Errorf("query: %w", context.Canceled)
	interrupted := fmt.Errorf("query: %w", sqlite3.INTERRUPT)
	for _, c := range []struct {
		name string
		ctx  context.Context
		err  error
		want slog.Level
	}{
		{"cancelled", gone, canceled, slog.LevelWarn},
		{"interrupted", gone, interrupted, slog.LevelWarn},
		{"another failure of a gone request", gone, errors.New("disk full"), slog.LevelError},
		{"cancelled in a live request", context.Background(), canceled, slog.LevelError},
		{"interrupted in a live request", context.Background(), interrupted, slog.LevelError},
	} {
		if got := srv.ErrorLevel(c.ctx, c.err); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestErrorMail_CutSettingsActionIsNotMailed(t *testing.T) {
	a := mailingApp(t)
	var srv *web.Server
	srv = server(t, a, web.Route{Method: "GET", Pattern: "/_cut", Access: web.Public,
		Handle: func(w http.ResponseWriter, rq *web.Request) error {
			gone, leave := context.WithCancel(rq.R.Context())
			leave()
			return srv.ActionFailed(gone, w, rq, context.Canceled)
		}})
	testkit.NewClient(t, a, srv).Get("/_cut").Status(http.StatusFound)
	if mails := a.ErrorMails(t); len(mails) != 0 {
		t.Errorf("mails %+v", mails)
	}
	if logs := a.Logs(); !strings.Contains(logs, `"level":"WARN","msg":"Changing a role failed"`) {
		t.Errorf("logs:\n%s", logs)
	}
}

// pathFull is a full disk as os.File reports it, naming the file.
type pathFull struct{ path string }

func (p pathFull) Write([]byte) (int, error) {
	return 0, &fs.PathError{Op: "write", Path: p.path, Err: syscall.ENOSPC}
}

// A full disk is one message however many requests meet it, so the request's
// own spool folder is not in it.
func TestSpool_ErrorTextHasNoFolderName(t *testing.T) {
	a := mailingApp(t)
	_, cl := settingsClient(t, a)
	defer web.SetSpoolOutput(func(f *os.File) io.Writer { return pathFull{f.Name()} })()
	cl.PostMultipart("/memories", testkit.Part{Name: "media[]", Filename: "a.jpg", Body: []byte("x")}).
		Status(http.StatusInternalServerError)
	mails := a.ErrorMails(t)
	if len(mails) != 1 || mails[0].Subject != "[Klog] Error: web: spool file: no space left on device" {
		t.Errorf("mails %+v", mails)
	}
	if strings.Contains(a.Logs(), ".part") {
		t.Errorf("the path is in the log:\n%s", a.Logs())
	}
}
