package app

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/mail"
)

const maintainer = "KLOG_MAINTAINER_EMAIL=admin@example.com"

// slowSender records after 300 ms, so a caller that did not wait for its
// mail would be done first.
type slowSender struct {
	mu   sync.Mutex
	sent []mail.Message
}

func (s *slowSender) Send(ctx context.Context, m mail.Message) error {
	select {
	case <-time.After(300 * time.Millisecond):
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, m)
	return nil
}

func (s *slowSender) mails() []mail.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mail.Message(nil), s.sent...)
}

func TestApp_CloseDrainsErrorMail(t *testing.T) {
	sender := &slowSender{}
	a, err := New(context.Background(), testConfig(t, maintainer), Options{Migrate: true, Mail: sender})
	if err != nil {
		t.Fatal(err)
	}
	a.Logger.Error("boom")
	if err := a.CloseRunning(); err != nil {
		t.Fatal(err)
	}
	if got := sender.mails(); len(got) != 1 || got[0].Subject != "[Klog] Error: boom" {
		t.Errorf("mails %+v", got)
	}
}

// A database that cannot be opened is mailed to KLOG_MAINTAINER_EMAIL, and
// the data folder says so for the next start.
func TestApp_StoreOpenFailureMailsTheEnvMaintainer(t *testing.T) {
	cfg := testConfig(t, maintainer)
	if err := os.WriteFile(cfg.DatabasePath(), []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	sender := &slowSender{}
	for range 2 {
		if a, err := New(context.Background(), cfg, Options{Mail: sender}); err == nil {
			_ = a.CloseRunning()
			t.Fatal("New opened it")
		}
	}
	got := sender.mails()
	if len(got) != 1 || got[0].To.Email != "admin@example.com" || !strings.Contains(got[0].Subject, "opening ") {
		t.Fatalf("mails %+v", got)
	}
	markers, err := filepath.Glob(filepath.Join(cfg.DataDir, "locks", "errormail-*"))
	if err != nil || len(markers) != 1 {
		t.Errorf("markers %v %v", markers, err)
	}
}

func TestApp_ErrorMailHoldsNoConfiguredSecret(t *testing.T) {
	cfg := testConfig(t, maintainer, "KLOG_SMTP_PASSWORD=smtp-password-value")
	sender := &slowSender{}
	a, err := New(context.Background(), cfg, Options{Migrate: true, Mail: sender})
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{cfg.Secret.Reveal(), cfg.PreviousSecrets[0].Reveal(), cfg.Mail.SMTPPassword.Reveal()}
	a.Logger.Error("leak " + strings.Join(secrets, " "))
	if err := a.CloseRunning(); err != nil {
		t.Fatal(err)
	}
	got := sender.mails()
	if len(got) != 1 {
		t.Fatalf("%d mails", len(got))
	}
	for _, s := range secrets {
		if strings.Contains(got[0].Subject+got[0].HTML, s[:12]) {
			t.Errorf("the mail holds a secret:\n%s", got[0].HTML)
		}
	}
}

func TestServe_DrainsErrorMail(t *testing.T) {
	sender := &slowSender{}
	a, err := New(context.Background(), testConfig(t, maintainer),
		Options{Migrate: true, Lock: true, Tmp: true, Mail: sender})
	if err != nil {
		t.Fatal(err)
	}
	s := startServing(t, a, ServeOptions{})
	a.Logger.Error("while serving")
	s.stop()
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := sender.mails(); len(got) != 1 || got[0].Subject != "[Klog] Error: while serving" {
		t.Errorf("mails %+v", got)
	}
}

func TestServe_ItsOwnFailureIsMailed(t *testing.T) {
	sender := &slowSender{}
	a, err := New(context.Background(), testConfig(t, maintainer),
		Options{Migrate: true, Lock: true, Tmp: true, Mail: sender})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if err := a.Serve(context.Background(), ServeOptions{Listener: ln, Handler: &fakeHandler{}}); err == nil {
		t.Fatal("Serve on a closed listener returned nil")
	}
	if got := sender.mails(); len(got) != 1 || !strings.Contains(got[0].HTML, "closed network connection") {
		t.Errorf("mails %+v", got)
	}
}
