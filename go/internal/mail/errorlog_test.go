package mail_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/textproto"
	"os"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/EmailLogHandlerTest.php and the maintainer tests,
// over an app's own logger, and the parts that are Go's: the queue, the
// window's record and what a mail leaves out.

const admin = "admin@example.com"

// errorApp is an app whose KLOG_MAINTAINER_EMAIL is env.
func errorApp(t *testing.T, env string, opts ...testkit.Option) *testkit.App {
	t.Helper()
	return testkit.New(t, append([]testkit.Option{testkit.WithEnv("KLOG_MAINTAINER_EMAIL=" + env)}, opts...)...)
}

var (
	preMessage = regexp.MustCompile(`(?s)<p><strong>Message:</strong></p>\s*<pre[^>]*>(.*?)</pre>`)
	preTrace   = regexp.MustCompile(`(?s)<p><strong>Stack Trace:</strong></p>\s*<pre[^>]*>(.*?)</pre>`)
	heading    = regexp.MustCompile(`<h2 style="color: #dc2626;">(\w+) in `)
)

// part is what m's HTML holds where re finds it, as it reads.
func part(re *regexp.Regexp, m mail.Message) string {
	found := re.FindStringSubmatch(m.HTML)
	if found == nil {
		return ""
	}
	return html.UnescapeString(found[1])
}

// onlyMail drains a's error mail and returns the one message it holds.
func onlyMail(t *testing.T, a *testkit.App) mail.Message {
	t.Helper()
	got := a.ErrorMails(t)
	if len(got) != 1 {
		t.Fatalf("%d error mails, want 1", len(got))
	}
	return got[0]
}

func recipients(ms []mail.Message) []string {
	var to []string
	for _, m := range ms {
		to = append(to, m.To.Email)
	}
	return to
}

func setting(t *testing.T, a *testkit.App, key string) string {
	t.Helper()
	v, _, err := store.Setting(context.Background(), a.Store.Read(), key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func saveSetting(t *testing.T, a *testkit.App, key, value string) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, key, store.NewText(value), a.Clock().Now())
	}); err != nil {
		t.Fatal(err)
	}
}

func windowSet(t *testing.T, a *testkit.App, message string) bool {
	t.Helper()
	sum := md5.Sum([]byte(message))
	_, found, err := store.GetKV(context.Background(), a.Store.Read(), "error_email:"+hex.EncodeToString(sum[:]), a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_SendsAnEmailWhenAnErrorIsLogged(t *testing.T) {
	a := errorApp(t, admin)
	a.Logger.Error("Test error")
	m := onlyMail(t, a)
	if m.To.Email != admin || m.Subject != "[Klog] Error: Test error" || part(preMessage, m) != "Test error" || part(heading, m) != "Error" {
		t.Errorf("to %q, subject %q, message %q, level %q", m.To.Email, m.Subject, part(preMessage, m), part(heading, m))
	}
}

// notMailed logs below error, then an error, which is the only mail.
func notMailed(t *testing.T, level slog.Level) {
	t.Helper()
	a := errorApp(t, admin)
	a.Logger.Log(context.Background(), level, "quiet")
	a.Logger.Error("after")
	if got := part(preMessage, onlyMail(t, a)); got != "after" {
		t.Errorf("mailed %q", got)
	}
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_DoesNotSendForWarningLevelLogs(t *testing.T) {
	notMailed(t, slog.LevelWarn)
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_DoesNotSendForInfoLevelLogs(t *testing.T) {
	notMailed(t, slog.LevelInfo)
}

// mailedAt logs at level and wants one mail that calls it name.
func mailedAt(t *testing.T, level slog.Level, name string) {
	t.Helper()
	a := errorApp(t, admin)
	a.Logger.Log(context.Background(), level, name+" failure")
	if got := part(heading, onlyMail(t, a)); got != name {
		t.Errorf("level %q, want %q", got, name)
	}
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_SendsForCriticalLevelLogs(t *testing.T) {
	mailedAt(t, slog.LevelError+4, "Critical")
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_SendsForEmergencyLevelLogs(t *testing.T) {
	mailedAt(t, slog.LevelError+12, "Emergency")
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_IncludesStackTraceWhenExceptionIsInContext(t *testing.T) {
	a := errorApp(t, admin)
	a.Logger.Error("Error with trace", "err", errors.New("Boom"))
	m := onlyMail(t, a)
	if part(preMessage, m) != "Boom" || part(preTrace, m) != "Boom" {
		t.Errorf("message %q, trace %q", part(preMessage, m), part(preTrace, m))
	}
}

func TestEmailLogHandler_EmailLogHandler_SendingErrorEmails_SendsEmailToMAINTAINEREMAILWhenConfigured(t *testing.T) {
	a := errorApp(t, "maintainer@example.com")
	a.CreateUser(t, "user1@example.com", store.RoleAdmin)
	a.Logger.Error("Test error")
	if got := onlyMail(t, a).To.Email; got != "maintainer@example.com" {
		t.Errorf("to %q", got)
	}
}

func TestEmailLogHandler_EmailLogHandler_RecipientFallback_FallsBackToTheFirstUserWhenNoMaintainerConfigured(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "user1@example.com", store.RoleMember)
	a.CreateUser(t, "user2@example.com", store.RoleMember)
	a.Logger.Error("Test error")
	if got := onlyMail(t, a).To.Email; got != "user1@example.com" {
		t.Errorf("to %q", got)
	}
}

func TestEmailLogHandler_EmailLogHandler_RecipientFallback_SavesTheSuccessfulRecipientToAppSettingsUnderTheAutoDiscoveryKey(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "user1@example.com", store.RoleMember)
	a.Logger.Error("Test error")
	a.DrainErrorMail(t)
	if got := setting(t, a, mail.DiscoveredMaintainerSetting); got != "user1@example.com" {
		t.Errorf("discovered %q", got)
	}
	if got := setting(t, a, mail.MaintainerSetting); got != "" {
		t.Errorf("maintainer %q", got)
	}
}

func TestEmailLogHandler_EmailLogHandler_RecipientFallback_UsesStoredSettingOnSubsequentErrors(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "user1@example.com", store.RoleMember)
	saveSetting(t, a, mail.MaintainerSetting, "stored@example.com")
	a.Logger.Error("Test error")
	if got := onlyMail(t, a).To.Email; got != "stored@example.com" {
		t.Errorf("to %q", got)
	}
}

func TestEmailLogHandler_EmailLogHandler_RecipientFallback_DoesNotCrashWhenNoRecipientsAreAvailable(t *testing.T) {
	a := errorApp(t, "")
	a.Logger.Error("Test error")
	if got := a.ErrorMails(t); len(got) != 0 {
		t.Errorf("%d mails", len(got))
	}
	if !windowSet(t, a, "Test error") {
		t.Error("the message's window did not start")
	}
}

func TestEmailLogHandler_EmailLogHandler_RecipientFallback_DoesNotSaveMaintainerWhenUsingEnvVar(t *testing.T) {
	a := errorApp(t, "env@example.com")
	a.Logger.Error("Test error")
	onlyMail(t, a)
	if got := setting(t, a, mail.MaintainerSetting) + setting(t, a, mail.DiscoveredMaintainerSetting); got != "" {
		t.Errorf("saved %q", got)
	}
}

// refuse makes a's mailer fail for the addresses, and returns every
// recipient tried.
func refuse(a *testkit.App, addresses ...string) *[]string {
	tried := &[]string{}
	a.Mail().OnSend(func(m mail.Message) error {
		*tried = append(*tried, m.To.Email)
		if slices.Contains(addresses, m.To.Email) {
			return errors.New("Recipient refused")
		}
		return nil
	})
	return tried
}

func TestEmailLogHandler_EmailLogHandler_ARefusedAddress_IsNotCarriedIntoTheNextSend(t *testing.T) {
	a := errorApp(t, "env@example.com")
	a.CreateUser(t, "user1@example.com", store.RoleMember)
	a.CreateUser(t, "user2@example.com", store.RoleMember)
	tried := refuse(a, "env@example.com", "user1@example.com")
	a.Logger.Error("Test error")
	a.DrainErrorMail(t)
	if want := []string{"env@example.com", "user1@example.com", "user2@example.com"}; !slices.Equal(*tried, want) {
		t.Errorf("tried %v, want %v", *tried, want)
	}
	if got := setting(t, a, mail.DiscoveredMaintainerSetting); got != "user2@example.com" {
		t.Errorf("discovered %q", got)
	}
	if !strings.Contains(a.Logs(), "Klog could not send an error email: Recipient refused") {
		t.Error("why it failed is not in the log")
	}
}

func TestEmailLogHandler_EmailLogHandler_WhatIsLeftOutOfTheMail_MailsADatabaseErrorWithoutItsSQLAndBoundValues(t *testing.T) {
	const value = "bound-secret-value"
	cases := map[string]func(a *testkit.App, err error){
		"thrown as it is": func(a *testkit.App, err error) { a.Logger.Error(err.Error(), "err", err) },
		"wrapped twice, as a view error is": func(a *testkit.App, err error) {
			err = fmt.Errorf("%w (again)", fmt.Errorf("%w (View: page)", err))
			a.Logger.Error(err.Error(), "err", err)
		},
		"named twice in words of its own": func(a *testkit.App, err error) {
			a.Logger.Error(fmt.Sprintf("Save failed: %v / %v", err, err), "err", fmt.Errorf("Save failed: %w / %w", err, err))
		},
	}
	for name, log := range cases {
		t.Run(name, func(t *testing.T) {
			a := errorApp(t, admin)
			a.Sensitive(value)
			_, err := a.Store.Read().QueryContext(context.Background(), "select * from nowhere where token = ?", value)
			if err == nil {
				t.Fatal("the query did not fail")
			}
			log(a, err)
			m := onlyMail(t, a)
			if got := part(preMessage, m); !strings.Contains(got, "no such table: nowhere") {
				t.Errorf("message %q", got)
			}
			if all := m.Subject + m.HTML; strings.Contains(all, value) || strings.Contains(all, "select * from") {
				t.Errorf("the mail holds the query:\n%s", all)
			}
		})
	}
}

func TestEmailLogHandler_EmailLogHandler_WhatIsLeftOutOfTheMail_MailsAnErrorAsItWasLoggedWhenItsTextLooksLikeALogPlaceholder(t *testing.T) {
	const message = "Bad input {exception} {userId} %s"
	a := errorApp(t, admin)
	a.Logger.Error(message, "userId", 7)
	if got := part(preMessage, onlyMail(t, a)); got != message {
		t.Errorf("message %q", got)
	}
}

func TestEmailLogHandler_EmailLogHandler_WhatIsLeftOutOfTheMail_MailsAMailErrorWithoutTheAddressItNames(t *testing.T) {
	const private = "private@example.test"
	reply := &textproto.Error{Code: 550, Msg: "5.1.1 <" + private + ">: refused"}
	const cut = " The full error is in the server log."
	cases := map[string]struct {
		err  error
		want string
	}{
		"a refused recipient": {
			mail.NewSendError(fmt.Errorf("mail: smtp mail.example.test:587: %w", reply)),
			"mail: smtp mail.example.test:587: 550." + cut,
		},
		"a refused recipient, inside a wrapper": {
			fmt.Errorf("Invite failed: %w. Try again.", mail.NewSendError(reply)),
			"Invite failed: 550." + cut + ". Try again.",
		},
		"a mail service that names the address itself": {
			mail.NewSendError(errors.New("Request failed. Reason: " + private + " is not verified.")),
			"mail: smtp: *errors.errorString." + cut,
		},
		"a sign-in name that is an address": {
			mail.NewSendError(fmt.Errorf("sign-in failed for %q: %w", private, &textproto.Error{Code: 535, Msg: "no"})),
			"mail: smtp: *textproto.Error." + cut,
		},
		"no address": {
			mail.NewSendError(errors.New(`connection to "mail.example.test:587" timed out`)),
			`connection to "mail.example.test:587" timed out`,
		},
		"an address the mailer cannot use": {
			&mail.AddressError{Address: "name(note)@example.test"},
			`mail: invalid address "[address]"`,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			a := errorApp(t, admin)
			a.Logger.Error(c.err.Error(), "err", c.err)
			m := onlyMail(t, a)
			if got := part(preMessage, m); got != c.want {
				t.Errorf("message %q, want %q", got, c.want)
			}
			for _, secretPart := range []string{private, "name(note)", "refused"} {
				if strings.Contains(html.UnescapeString(m.Subject+m.HTML), secretPart) {
					t.Errorf("the mail holds %q:\n%s", secretPart, m.HTML)
				}
			}
		})
	}
}

// loop is an error whose chain comes back to itself.
type loop struct {
	text string
	next *loop
}

func (l *loop) Error() string { return l.text }
func (l *loop) Unwrap() error { return l.next }

func TestEmailLogHandler_EmailLogHandler_WhatIsLeftOutOfTheMail_StillMailsAnErrorWhoseChainLoopsBackOnItself(t *testing.T) {
	outer := &loop{text: "Outer"}
	outer.next = &loop{text: "Inner", next: outer}
	a := errorApp(t, admin)
	a.Logger.Error("Outer", "err", outer)
	m := onlyMail(t, a)
	if part(preMessage, m) != "Outer" || !strings.HasPrefix(part(preTrace, m), "Outer\nInner\nOuter\n") {
		t.Errorf("message %q, trace %q", part(preMessage, m), part(preTrace, m))
	}
}

func TestEmailLogHandler_EmailLogHandler_WhatIsLeftOutOfTheMail_SendsOneMailForAFailingQueryWhateverItsValues(t *testing.T) {
	a := errorApp(t, admin)
	for _, value := range []string{"first", "second"} {
		_, err := a.Store.Read().QueryContext(context.Background(), "select * from nowhere where token = ?", value)
		a.Logger.Error(err.Error(), "err", err)
		a.DrainErrorMail(t)
	}
	onlyMail(t, a)
}

//go:noinline
func failWith(password string, n int) {
	panic("Save failed for " + fmt.Sprint(n+len(password)*0))
}

func TestEmailLogHandler_EmailLogHandler_WhatIsLeftOutOfTheMail_MailsTheStackTraceWithoutArguments(t *testing.T) {
	var stack string
	func() {
		defer func() {
			if recover() != nil {
				stack = string(debug.Stack())
			}
		}()
		failWith("pw-secret", 7)
	}()
	if !regexp.MustCompile(`failWith\(\{0x`).MatchString(stack) {
		t.Fatalf("Go printed no argument words:\n%s", stack)
	}
	a := errorApp(t, admin)
	a.Logger.Error("Save failed", "stack", stack)
	trace := part(preTrace, onlyMail(t, a))
	if !strings.Contains(trace, ".failWith()\n\t") {
		t.Errorf("trace %q", trace)
	}
	// Every call line ends "()", and every other line is as Go printed it.
	was, is := strings.Split(stack, "\n"), strings.Split(trace, "\n")
	if len(was) != len(is) {
		t.Fatalf("%d lines became %d", len(was), len(is))
	}
	for i, line := range is {
		if strings.HasPrefix(line, "\t") || !strings.HasSuffix(line, ")") {
			if line != was[i] {
				t.Errorf("line %q was %q", line, was[i])
			}
		} else if !strings.HasSuffix(line, "()") {
			t.Errorf("arguments left in %q", line)
		}
	}
}

func TestEmailLogHandler_EmailLogHandler_RateLimiting_SendsOnlyOneEmailPerErrorWithinTheThrottleWindow(t *testing.T) {
	a := errorApp(t, admin)
	for range 3 {
		a.Logger.Error("Duplicate error")
		a.DrainErrorMail(t)
	}
	onlyMail(t, a)
}

func TestEmailLogHandler_EmailLogHandler_RateLimiting_SendsSeparateEmailsForDifferentErrorMessages(t *testing.T) {
	a := errorApp(t, admin)
	a.Logger.Error("Error A")
	a.Logger.Error("Error B")
	if got := a.ErrorMails(t); len(got) != 2 {
		t.Errorf("%d mails", len(got))
	}
}

// The window is 15 minutes, in the database.
func TestErrorMail_KeyInKVFor15Minutes(t *testing.T) {
	a := errorApp(t, admin)
	log := func() {
		a.Logger.Error("Duplicate error")
		a.DrainErrorMail(t)
	}
	log()
	if !windowSet(t, a, "Duplicate error") {
		t.Fatal("no key in the kv table")
	}
	a.Clock().Advance(15*time.Minute - time.Second)
	log()
	onlyMail(t, a)
	a.Clock().Advance(time.Second)
	log()
	if got := a.ErrorMails(t); len(got) != 2 {
		t.Errorf("%d mails after the window", len(got))
	}
}

func TestErrorMail_KVWriteFailsUsesMemory(t *testing.T) {
	a := errorApp(t, admin)
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `CREATE TRIGGER no_window BEFORE INSERT ON kv BEGIN SELECT RAISE(ABORT, 'no'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a.Logger.Error("Duplicate error")
		a.DrainErrorMail(t)
	}
	onlyMail(t, a)
}

func TestEmailLogHandler_EmailLogHandler_InfiniteLoopPrevention_DoesNotRecurseWhenSendingEmailTriggersLogging(t *testing.T) {
	a := errorApp(t, admin)
	a.Mail().OnSendContext(func(ctx context.Context, _ mail.Message) error {
		a.Logger.ErrorContext(ctx, "Recursive error from mail")
		return nil
	})
	a.Logger.Error("Original error")
	if got := part(preMessage, onlyMail(t, a)); got != "Original error" {
		t.Errorf("mailed %q", got)
	}
}

func TestErrorMail_MessageAndChainFromErr(t *testing.T) {
	err := fmt.Errorf("saving: %w", errors.New("disk full"))
	for name, log := range map[string]func(l *slog.Logger){
		"an attribute": func(l *slog.Logger) { l.Error("Could not save", "err", err) },
		"given by With": func(l *slog.Logger) {
			l.With("err", err).With("route", "x").Error("Could not save", "stack", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := errorApp(t, admin)
			log(a.Logger)
			m := onlyMail(t, a)
			if part(preMessage, m) != "saving: disk full" || part(preTrace, m) != "saving: disk full\ndisk full" {
				t.Errorf("message %q, trace %q", part(preMessage, m), part(preTrace, m))
			}
		})
	}
	// Under a group neither attribute is the record's own.
	a := errorApp(t, admin)
	a.Logger.WithGroup("job").Error("Could not save", "err", err)
	m := onlyMail(t, a)
	if part(preMessage, m) != "Could not save" || part(preTrace, m) != "" {
		t.Errorf("message %q, trace %q", part(preMessage, m), part(preTrace, m))
	}
}

// Secrets of 8 bytes or more are replaced in the message and the trace.
func TestErrorMail_ScrubsSecrets(t *testing.T) {
	const key, password, short = "a-secret-key-of-the-app", "smtp-password-value", "short"
	out := &sender{}
	h := mail.NewErrorHandler(mail.ErrorOptions{
		Next: slog.NewJSONHandler(io.Discard, nil), Sender: out, Env: admin, Now: time.Now,
		Secrets: []secret.Value{secret.New(key), secret.New(password), secret.New(short), secret.New("")},
		Site:    mail.Site{AppName: "Klog", From: mail.Address{Email: "klog@example.com"}},
	})
	slog.New(h).Error("leak: "+key+" "+password+" "+short, "stack", "goroutine "+password)
	drain(t, h)
	want := "leak: " + secret.Redacted + " " + secret.Redacted + " " + short
	if got := out.messages(); !slices.Equal(got, []string{want}) {
		t.Errorf("message %q, want %q", got, want)
	}
	if got := part(preTrace, out.sent[0]); got != "goroutine "+secret.Redacted {
		t.Errorf("trace %q", got)
	}
}

func TestErrorMail_CutsLongText(t *testing.T) {
	a := errorApp(t, admin)
	a.Logger.Error(strings.Repeat("é", 40<<10), "stack", strings.Repeat("y", 70<<10))
	m := onlyMail(t, a)
	for _, got := range []string{part(preMessage, m), part(preTrace, m)} {
		if len(got) != 64<<10+len("\n[cut]") || !strings.HasSuffix(got, "\n[cut]") {
			t.Errorf("%d bytes ending %q", len(got), got[len(got)-8:])
		}
	}
}

// A new local port on every attempt is still one message.
func TestErrorMail_SameTimeoutMailedOnce(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	a := errorApp(t, admin)
	var texts []string
	for range 2 {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close() // held, so the second gets a port of its own
		if err := c.SetReadDeadline(time.Now().Add(time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		_, err = c.Read(make([]byte, 1))
		if err == nil {
			t.Fatal("no timeout")
		}
		texts = append(texts, err.Error())
		a.Logger.Error(err.Error(), "err", err)
		a.DrainErrorMail(t)
	}
	if texts[0] == texts[1] {
		t.Fatalf("both errors read %q", texts[0])
	}
	if got := part(preMessage, onlyMail(t, a)); got != texts[0] {
		t.Errorf("mailed %q, want the first as it was: %q", got, texts[0])
	}
}

// invite gives the user a pending or an accepted invite.
func invite(t *testing.T, a *testkit.App, userID int64, accepted bool) {
	t.Helper()
	now := a.Clock().Now()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		i, err := store.InsertInvite(tx.Context(), tx, userID, fmt.Sprintf("token-%d", userID), now.Add(48*time.Hour), now)
		if err != nil || !accepted {
			return err
		}
		_, err = store.ClaimInvite(tx.Context(), tx, i.ID, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// sender counts and can hold a send until released.
type sender struct {
	mu    sync.Mutex
	sent  []mail.Message
	began chan struct{} // receives once per send, when set
	hold  chan struct{} // a send waits for it, or for its context
}

func (s *sender) Send(ctx context.Context, m mail.Message) error {
	if s.began != nil {
		s.began <- struct{}{}
	}
	if s.hold != nil {
		select {
		case <-s.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, m)
	return nil
}

func (s *sender) messages() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.sent {
		out = append(out, part(preMessage, m))
	}
	return out
}

// bare is a handler with no database, sending to s and logging to the
// buffer it returns.
func bare(s mail.Sender, capacity int, now func() time.Time) (*mail.ErrorHandler, *logBuffer) {
	out := &logBuffer{}
	return mail.NewErrorHandler(mail.ErrorOptions{
		Next: slog.NewJSONHandler(out, nil), Sender: s, Env: admin, Now: now, Capacity: capacity,
		Site: mail.Site{AppName: "Klog", From: mail.Address{Email: "klog@example.com"}},
	}), out
}

type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func drain(t *testing.T, h *mail.ErrorHandler) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

// A full queue never makes the caller wait: the record stays in the log, and
// one warning says so.
func TestErrorMail_FullQueueDrops(t *testing.T) {
	s := &sender{began: make(chan struct{}, 10), hold: make(chan struct{})}
	h, logs := bare(s, 1, time.Now)
	log := slog.New(h)
	log.Error("A")
	<-s.began // A is being sent, the queue is empty
	log.Error("B")
	log.Error("C")
	log.Error("D")
	if got := strings.Count(logs.String(), "queue is full"); got != 1 {
		t.Errorf("%d warnings:\n%s", got, logs)
	}
	for _, m := range []string{"A", "B", "C", "D"} {
		if !strings.Contains(logs.String(), `"msg":"`+m+`"`) {
			t.Errorf("%s is not in the log", m)
		}
	}
	if h.Pending() != 2 {
		t.Errorf("%d pending", h.Pending())
	}
	close(s.hold)
	drain(t, h)
	if got := s.messages(); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("sent %v", got)
	}
}

func TestErrorMail_SameMessageQueuedOnce(t *testing.T) {
	s := &sender{began: make(chan struct{}, 10), hold: make(chan struct{})}
	h, _ := bare(s, 0, time.Now)
	log := slog.New(h)
	log.Error("A")
	<-s.began
	log.Error("A")
	if h.Pending() != 1 {
		t.Errorf("%d pending", h.Pending())
	}
	close(s.hold)
	drain(t, h)
	if got := s.messages(); len(got) != 1 {
		t.Errorf("sent %v", got)
	}
}

// A repeating error takes one place in the queue, so it cannot fill it.
func TestErrorMail_SameMessageTakesOnePlace(t *testing.T) {
	s := &sender{began: make(chan struct{}, 10), hold: make(chan struct{})}
	h, logs := bare(s, 1, time.Now)
	log := slog.New(h)
	log.Error("A")
	<-s.began
	log.Error("B")
	log.Error("B")
	log.Error("B")
	if strings.Contains(logs.String(), "queue is full") {
		t.Errorf("a repeat was counted as another record:\n%s", logs)
	}
	close(s.hold)
	drain(t, h)
	if got := s.messages(); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("sent %v", got)
	}
}

// The full queue is warned about again once it has emptied in between.
func TestErrorMail_FullQueueWarnsAgainAfterItEmptied(t *testing.T) {
	s := &sender{began: make(chan struct{}, 10), hold: make(chan struct{})}
	h, logs := bare(s, 1, time.Now)
	log := slog.New(h)
	for round, names := range [][3]string{{"A", "B", "C"}, {"D", "E", "F"}} {
		log.Error(names[0])
		<-s.began
		log.Error(names[1])
		log.Error(names[2])
		if got := strings.Count(logs.String(), "queue is full"); got != round+1 {
			t.Errorf("round %d: %d warnings", round, got)
		}
		// One release each for the send under way and the queued one.
		s.hold <- struct{}{}
		<-s.began
		s.hold <- struct{}{}
		drain(t, h)
	}
}

// A send that Close cut short was not made, so no window starts and the next
// start mails it.
func TestErrorMail_CutSendStartsNoWindow(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	held := &sender{began: make(chan struct{}, 10), hold: make(chan struct{})}
	h, _ := bare(held, 0, time.Now)
	h.UseData(root)
	slog.New(h).Error("cut")
	<-held.began
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.Close(ended); err == nil {
		t.Fatal("close reports nothing")
	}
	s := &sender{}
	again, _ := bare(s, 0, time.Now)
	again.UseData(root)
	slog.New(again).Error("cut")
	drain(t, again)
	if got := s.messages(); !slices.Equal(got, []string{"cut"}) {
		t.Errorf("sent %v", got)
	}
}

// D139: an address PHP cannot put on a mail ends its attempt, and caches
// nothing. One that only this mailer refuses (D113) is passed over.
func TestErrorMail_UnusableAddress(t *testing.T) {
	for _, c := range []struct {
		name, stored, first string
		tried               []string
		window              bool
	}{
		{"the maintainer's", "nonsense", "user1@example.com", []string{"nonsense"}, false},
		{"a user's", "", "nonsense", []string{"nonsense"}, false},
		{"only Go's", "a @example.com", "user1@example.com", []string{"a @example.com", "user1@example.com"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := errorApp(t, "")
			a.CreateUser(t, c.first, store.RoleMember)
			a.CreateUser(t, "user2@example.com", store.RoleMember)
			if c.stored != "" {
				saveSetting(t, a, mail.MaintainerSetting, c.stored)
			}
			var tried []string
			a.Mail().OnSend(func(m mail.Message) error {
				tried = append(tried, m.To.Email)
				if m.To.Email == c.stored || m.To.Email == "nonsense" {
					return fmt.Errorf("mail: to: %w", &mail.AddressError{Address: m.To.Email})
				}
				return nil
			})
			a.Logger.Error("Test error")
			a.DrainErrorMail(t)
			if !slices.Equal(tried, c.tried) {
				t.Errorf("tried %q, want %q", tried, c.tried)
			}
			if got := windowSet(t, a, "Test error"); got != c.window {
				t.Errorf("window %v, want %v", got, c.window)
			}
		})
	}
}

func TestErrorMail_DrainEndsWithItsContext(t *testing.T) {
	s := &sender{began: make(chan struct{}, 10), hold: make(chan struct{})}
	h, logs := bare(s, 0, time.Now)
	log := slog.New(h)
	log.Error("A")
	log.Error("B")
	<-s.began
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.Drain(ended); err == nil || !strings.Contains(err.Error(), "2 error mails not sent") {
		t.Errorf("drain: %v", err)
	}
	// Close cancels the send that hangs, and nothing is mailed after it.
	if err := h.Close(ended); err == nil {
		t.Error("close reports nothing")
	}
	log.Error("C")
	if h.Pending() != 0 || len(s.messages()) != 0 {
		t.Errorf("%d pending, sent %v", h.Pending(), s.messages())
	}
	if strings.Contains(logs.String(), "could not send") {
		t.Errorf("a send cut short is reported as failed:\n%s", logs)
	}
}

type panicking struct{ sender }

func (p *panicking) Send(ctx context.Context, m mail.Message) error {
	if strings.Contains(m.Subject, "first") {
		panic("broken sender")
	}
	return p.sender.Send(ctx, m)
}

func TestErrorMail_APanicInTheSenderDoesNotStopTheNextMail(t *testing.T) {
	s := &panicking{}
	h, logs := bare(s, 0, time.Now)
	log := slog.New(h)
	log.Error("first")
	log.Error("second")
	drain(t, h)
	if got := s.messages(); !slices.Equal(got, []string{"second"}) {
		t.Errorf("sent %v", got)
	}
	if !strings.Contains(logs.String(), "broken sender") {
		t.Error("the panic is not in the log")
	}
}

// A process that cannot open the database marks what it mailed in the data
// folder, so a restart does not mail it again for 15 minutes.
func TestErrorMail_NoStoreMarkerFile(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	now := testkit.Start
	s := &sender{}
	start := func(message string) {
		h, _ := bare(s, 0, func() time.Time { return now })
		h.UseData(root)
		slog.New(h).Error(message)
		drain(t, h)
	}
	markers := func() []string {
		var names []string
		f, err := root.Open("locks")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		entries, err := f.ReadDir(-1)
		if err != nil && err != io.EOF {
			t.Fatal(err)
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
		return names
	}
	start("no database")
	start("no database")
	if got := len(s.messages()); got != 1 {
		t.Fatalf("%d mails from two starts", got)
	}
	first := markers()
	if len(first) != 1 || !strings.HasPrefix(first[0], "errormail-") {
		t.Fatalf("markers %v", first)
	}
	now = now.Add(15 * time.Minute)
	start("something else")
	if got := markers(); len(got) != 1 || got[0] == first[0] {
		t.Errorf("markers %v: the ended one is to be gone", got)
	}
	start("no database")
	if got := len(s.messages()); got != 3 {
		t.Errorf("%d mails after the window", got)
	}
}

// TestErrorMail_RecipientsMatchPHP: who PHP's handler tries, in what order,
// what it saves and when a message's window starts.
func TestErrorMail_RecipientsMatchPHP(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/error_mail.json")
	if err != nil {
		t.Fatal(err)
	}
	type attempt struct {
		To      []string `json:"to"`
		Level   string   `json:"level"`
		Subject string   `json:"subject"`
		Message string   `json:"message"`
	}
	var g struct {
		Data struct {
			Send []struct {
				Case       string  `json:"case"`
				Env        *string `json:"env"`
				Stored     *string `json:"stored"`
				Discovered *string `json:"discovered"`
				Users      []struct {
					Email       string  `json:"email"`
					Deactivated bool    `json:"deactivated"`
					Invite      *string `json:"invite"`
				} `json:"users"`
				Refused []string `json:"refused"`
				Logs    []struct {
					Level   string `json:"level"`
					Message string `json:"message"`
				} `json:"logs"`
				Attempts []attempt `json:"attempts"`
				Settings struct {
					Maintainer *string `json:"maintainer_email"`
					Discovered *string `json:"maintainer_email_autodiscovered"`
				} `json:"settings"`
				Keys []bool `json:"keys"`
			} `json:"send"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Data.Send) == 0 {
		t.Fatal("no cases")
	}
	levels := map[string]slog.Level{
		"debug": slog.LevelDebug, "info": slog.LevelInfo, "notice": slog.LevelInfo + 2, "warning": slog.LevelWarn,
		"error": slog.LevelError, "critical": slog.LevelError + 4, "alert": slog.LevelError + 8, "emergency": slog.LevelError + 12,
	}
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	for _, c := range g.Data.Send {
		t.Run(c.Case, func(t *testing.T) {
			a := errorApp(t, deref(c.Env))
			for _, u := range c.Users {
				var opts []testkit.UserOption
				if u.Deactivated {
					opts = append(opts, testkit.Deactivated())
				}
				row := a.CreateUser(t, u.Email, store.RoleMember, opts...)
				if u.Invite != nil {
					invite(t, a, row.ID, *u.Invite == "accepted")
				}
			}
			if c.Stored != nil {
				saveSetting(t, a, mail.MaintainerSetting, *c.Stored)
			}
			if c.Discovered != nil {
				saveSetting(t, a, mail.DiscoveredMaintainerSetting, *c.Discovered)
			}
			var got []attempt
			a.Mail().OnSend(func(m mail.Message) error {
				got = append(got, attempt{[]string{m.To.Email}, part(heading, m), m.Subject, part(preMessage, m)})
				if slices.Contains(c.Refused, m.To.Email) {
					return errors.New("Recipient refused")
				}
				return nil
			})
			for i, l := range c.Logs {
				level, ok := levels[l.Level]
				if !ok {
					t.Fatalf("level %q", l.Level)
				}
				a.Logger.Log(context.Background(), level, l.Message)
				a.DrainErrorMail(t) // PHP sends before the next record
				if set := windowSet(t, a, l.Message); set != c.Keys[i] {
					t.Errorf("window %d set: %v, PHP %v", i, set, c.Keys[i])
				}
			}
			if !slices.EqualFunc(got, c.Attempts, func(x, y attempt) bool {
				return slices.Equal(x.To, y.To) && x.Level == y.Level && x.Subject == y.Subject && x.Message == y.Message
			}) {
				t.Errorf("attempts %+v\nPHP %+v", got, c.Attempts)
			}
			if got := setting(t, a, mail.MaintainerSetting); got != deref(c.Settings.Maintainer) {
				t.Errorf("maintainer %q, PHP %q", got, deref(c.Settings.Maintainer))
			}
			if got := setting(t, a, mail.DiscoveredMaintainerSetting); got != deref(c.Settings.Discovered) {
				t.Errorf("discovered %q, PHP %q", got, deref(c.Settings.Discovered))
			}
		})
	}
}
