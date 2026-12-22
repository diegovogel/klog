package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/testkit"
)

// What artisan reports, a command mails before it exits.

// slowSink is an SMTP server on 127.0.0.1 that greets after 300 ms, so a
// command that did not wait for its mail would be gone first.
type slowSink struct {
	port int

	mu    sync.Mutex
	mails []string
}

func startSlowSink(t *testing.T) *slowSink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &slowSink{port: ln.Addr().(*net.TCPAddr).Port}
	var wg sync.WaitGroup
	t.Cleanup(func() { ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.serve(c)
			}()
		}
	}()
	return s
}

func (s *slowSink) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	time.Sleep(300 * time.Millisecond)
	say := func(line string) { _, _ = io.WriteString(c, line+"\r\n") }
	say("220 sink")
	r := bufio.NewReader(c)
	var data strings.Builder
	inData := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch {
		case inData && line == ".\r\n":
			inData = false
			s.mu.Lock()
			s.mails = append(s.mails, data.String())
			s.mu.Unlock()
			say("250 ok")
		case inData:
			data.WriteString(line)
		case strings.HasPrefix(line, "DATA"):
			inData = true
			say("354 go on")
		case strings.HasPrefix(line, "QUIT"):
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (s *slowSink) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.mails...)
}

// mailingEnv is testEnv sending to sink, over a migrated database.
func mailingEnv(t *testing.T, sink *slowSink, extra ...string) []string {
	t.Helper()
	env, dir := testEnv(t, append([]string{
		"KLOG_MAIL_TRANSPORT=smtp", "KLOG_SMTP_HOST=127.0.0.1", "KLOG_SMTP_PORT=" + strconv.Itoa(sink.port),
		"KLOG_SMTP_TLS=none", "KLOG_MAIL_FROM=klog@example.com", "KLOG_MAINTAINER_EMAIL=admin@example.com",
	}, extra...)...)
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	return env
}

func runWith(t *testing.T, env []string, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut syncBuffer
	code := Main(context.Background(), args, IO{In: strings.NewReader(stdin), Out: &out, Err: &errOut, Env: env})
	return code, out.String(), errOut.String()
}

// A password with a NUL byte ends PHP's user:create with an exception, which
// is reported: the mail has left when the command returns.
func TestCLI_DrainsErrorMail(t *testing.T) {
	sink := startSlowSink(t)
	env := mailingEnv(t, sink)
	code, out, errOut := runWith(t, env, "Ada\nada@example.com\npass\x00word-long\npass\x00word-long\nadmin\n", "user", "create")
	if code != 1 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	mails := sink.got()
	if len(mails) != 1 || !strings.Contains(mails[0], "Subject: [Klog] Error: ") || !strings.Contains(mails[0], "To: <admin@example.com>") {
		t.Fatalf("mails %q\nstdout %q\nstderr %q", mails, out, errOut)
	}
	if strings.Contains(mails[0], "word-long") {
		t.Errorf("the mail holds the password:\n%s", mails[0])
	}
}

func TestCLI_RefusalsAndUsageErrorsAreNotMailed(t *testing.T) {
	sink := startSlowSink(t)
	env := mailingEnv(t, sink)
	for _, c := range []struct {
		stdin string
		args  []string
		code  int
	}{
		{"", []string{"user", "change-role", "nobody@example.com", "admin"}, 1},
		{"", []string{"user", "change-role", "nobody@example.com", "owner"}, 1},
		{"Ada\n", []string{"user", "create"}, 1},
		{"", []string{"user", "bogus"}, 2},
		{"", []string{"memories", "delete", "--nope"}, 2},
	} {
		if code, out, errOut := runWith(t, env, c.stdin, c.args...); code != c.code {
			t.Errorf("%v: exit %d\n%s%s", c.args, code, out, errOut)
		}
	}
	if mails := sink.got(); len(mails) != 0 {
		t.Errorf("mails %q", mails)
	}
}

func TestCLI_ServeThatCannotStartIsMailed(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	sink := startSlowSink(t)
	env := mailingEnv(t, sink, "KLOG_LISTEN="+taken.Addr().String())
	if code, out, errOut := runWith(t, env, "", "serve"); code != 1 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	if mails := sink.got(); len(mails) != 1 || !strings.Contains(mails[0], "address already in use") {
		t.Errorf("mails %q", mails)
	}
}

func TestCLI_PanicIsMailed(t *testing.T) {
	a := testkit.New(t, testkit.WithEnv("KLOG_MAINTAINER_EMAIL=admin@example.com"))
	err := guard(context.Background(), a.App, "clippings", func() error { panic("boom") })
	if err == nil || err.Error() != "panic: boom" {
		t.Fatalf("guard: %v", err)
	}
	mails := a.ErrorMails(t)
	if len(mails) != 1 || mails[0].Subject != "[Klog] Error: panic: boom" || !strings.Contains(mails[0].HTML, "goroutine ") {
		t.Errorf("mails %+v", mails)
	}
}

func TestCLI_StoppedCommandIsNotMailed(t *testing.T) {
	a := testkit.New(t, testkit.WithEnv("KLOG_MAINTAINER_EMAIL=admin@example.com"))
	stopped, stop := context.WithCancel(context.Background())
	stop()
	failed := errors.New("half done")
	if err := guard(stopped, a.App, "clippings", func() error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("guard: %v", err)
	}
	err := guard(context.Background(), a.App, "clippings", func() error { return context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("guard: %v", err)
	}
	if mails := a.ErrorMails(t); len(mails) != 0 {
		t.Errorf("%d mails", len(mails))
	}
}

// What PHP ends with an exception is printed once, as artisan does, and
// mailed; nothing else is written.
func TestCLI_ThrownErrorIsPrintedAlone(t *testing.T) {
	sink := startSlowSink(t)
	env := mailingEnv(t, sink)
	code, out, errOut := runWith(t, env, "Jane\njane@example.com\n", "user", "create")
	if code != 1 || !strings.HasSuffix(out, "NOT NULL constraint failed: users.password\n") || errOut != "" {
		t.Errorf("exit %d\nstdout %q\nstderr %q", code, out, errOut)
	}
	if mails := sink.got(); len(mails) != 1 {
		t.Errorf("%d mails", len(mails))
	}
}

// Before the first `klog serve` there is no database: a command says so, once,
// and neither logs nor mails it.
func TestCLI_ACommandBeforeTheFirstServeSaysToStartIt(t *testing.T) {
	sink := startSlowSink(t)
	env, dir := testEnv(t, "KLOG_MAIL_TRANSPORT=smtp", "KLOG_SMTP_HOST=127.0.0.1", "KLOG_SMTP_PORT="+strconv.Itoa(sink.port),
		"KLOG_SMTP_TLS=none", "KLOG_MAIL_FROM=klog@example.com", "KLOG_MAINTAINER_EMAIL=admin@example.com")
	const want = "there is no database yet; start `klog serve` once to create it"
	for _, args := range [][]string{
		{"user", "change-role", "a@example.com", "admin"}, {"memories", "delete", "-n"}, {"search", "reindex"},
		{"clippings", "screenshot"}, {"backup", filepath.Join(t.TempDir(), "klog.sqlite")},
		{"backup", "--media", filepath.Join(t.TempDir(), "backup")},
	} {
		code, out, errOut := runWith(t, env, "", args...)
		all := out + errOut
		if code != 1 || strings.Count(all, want) != 1 || strings.Contains(all, `"level":"ERROR"`) {
			t.Errorf("%q: exit %d\n%s", args, code, all)
		}
	}
	if mails := sink.got(); len(mails) != 0 {
		t.Errorf("mailed: %q", mails)
	}
	if _, err := os.Stat(filepath.Join(dir, "klog.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the database: %v", err)
	}
}
