package testkit

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/mail"
)

// MailRecorder is the app's mail sender in tests (Mail::fake): it keeps
// every message it was asked to send, and fails on demand.
type MailRecorder struct {
	mu     sync.Mutex
	sent   []mail.Message
	fail   []error
	onSend func(context.Context, mail.Message) error
}

// Send records m, unless a FailNext error is queued or the OnSend hook
// fails: then it returns that error and records nothing, as a transport
// that never delivered.
func (r *MailRecorder) Send(ctx context.Context, m mail.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	hook := r.onSend
	var queued error
	if len(r.fail) > 0 {
		queued, r.fail = r.fail[0], r.fail[1:]
	}
	r.mu.Unlock()
	if queued != nil {
		return queued
	}
	if hook != nil {
		if err := hook(ctx, m); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}

// FailNext makes the next send fail with err (each call queues one
// failure).
func (r *MailRecorder) FailNext(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = append(r.fail, err)
}

// OnSend runs fn inside every later send, before the message is recorded
// and outside the recorder's lock, so a test can act while a send is in
// flight; an error from fn fails that send. Nil removes the hook.
func (r *MailRecorder) OnSend(fn func(mail.Message) error) {
	if fn == nil {
		r.OnSendContext(nil)
		return
	}
	r.OnSendContext(func(_ context.Context, m mail.Message) error { return fn(m) })
}

// OnSendContext is OnSend with the send's context, to test what ends it.
func (r *MailRecorder) OnSendContext(fn func(context.Context, mail.Message) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.onSend = fn
}

// Sent is every recorded message, oldest first.
func (r *MailRecorder) Sent() []mail.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]mail.Message(nil), r.sent...)
}

// To is the recorded messages to the address email.
func (r *MailRecorder) To(email string) []mail.Message {
	var out []mail.Message
	for _, m := range r.Sent() {
		if m.To.Email == email {
			out = append(out, m)
		}
	}
	return out
}

// Last is the newest recorded message.
func (r *MailRecorder) Last() (mail.Message, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sent) == 0 {
		return mail.Message{}, false
	}
	return r.sent[len(r.sent)-1], true
}

// Reset forgets the recorded messages and any queued failure.
func (r *MailRecorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent, r.fail = nil, nil
}

// DrainErrorMail waits until no error mail waits to be sent, for at most
// 10 seconds.
func (a *App) DrainErrorMail(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.App.DrainErrorMail(ctx); err != nil {
		t.Fatalf("testkit: %v", err)
	}
}

// ErrorMails drains the error mail and returns the recorded error mails,
// oldest first. They are sent after the call that logged the error, so a
// test that counts other mail leaves them out with mail.IsErrorOccurred.
func (a *App) ErrorMails(t testing.TB) []mail.Message {
	t.Helper()
	a.DrainErrorMail(t)
	return a.errorMails()
}

func (a *App) errorMails() []mail.Message {
	var out []mail.Message
	for _, m := range a.mail.Sent() {
		if mail.IsErrorOccurred(m, a.Config.AppName) {
			out = append(out, m)
		}
	}
	return out
}

// SleepRecorder stands in for time.Sleep in the login timebox: it records
// each wait and returns at once (the test clock does not move).
type SleepRecorder struct {
	mu    sync.Mutex
	calls []time.Duration
}

// Sleep records d.
func (s *SleepRecorder) Sleep(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, d)
}

// Calls is every recorded wait, oldest first.
func (s *SleepRecorder) Calls() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Duration(nil), s.calls...)
}

// Reset forgets the recorded waits.
func (s *SleepRecorder) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = nil
}
