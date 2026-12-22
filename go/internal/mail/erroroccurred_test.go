package mail

import (
	"errors"
	"net/textproto"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

type goldenErrorMail struct {
	Render []struct {
		Case    string `json:"case"`
		AppName string `json:"app_name"`
		URL     string `json:"url"`
		Level   string `json:"level"`
		Message gstr   `json:"message"`
		Trace   *gstr  `json:"trace"`
		Subject gstr   `json:"subject"`
		HTML    gstr   `json:"html"`
	} `json:"render"`
	Send    any `json:"send"` // errorlog_test.go reads these
	Cleaned struct {
		Query struct {
			Mailed string `json:"mailed"`
			Value  string `json:"value"`
		} `json:"query"`
		RefusedRecipient struct {
			Mailed string `json:"mailed"`
		} `json:"refused_recipient"`
		UnusableAddress struct {
			Mailed string `json:"mailed"`
		} `json:"unusable_address"`
	} `json:"cleaned"`
}

func TestErrorOccurred_MatchesPHP(t *testing.T) {
	var g goldenErrorMail
	loadGolden(t, "error_mail.json", &g)
	if len(g.Render) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range g.Render {
		t.Run(c.Case, func(t *testing.T) {
			u, err := url.Parse(c.URL)
			if err != nil {
				t.Fatal(err)
			}
			site := Site{AppName: c.AppName, URL: u}
			trace := ""
			if c.Trace != nil {
				trace = c.Trace.s
			}
			m := ErrorOccurred(site, Address{Email: "to@example.com"}, ErrorReport{
				Level: c.Level, Message: c.Message.s, Trace: trace, At: time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC),
			})
			// PHP leaves line breaks and bytes that are not UTF-8 (the two
			// the golden holds never are) in the subject; a Go header cannot.
			want := strings.NewReplacer("\r", " ", "\n", " ", "\xff", "?", "\xfe", "?").Replace(c.Subject.s)
			if m.Subject != want {
				t.Errorf("subject %q, want %q", m.Subject, want)
			}
			// Planned difference 10 (D114): the tip names where Klog, not
			// the PHP app, takes a recipient from.
			const phpTip = `specified in <code>.env</code>, please see the README for more info.`
			const goTip = `specified on the Settings page or with <code>KLOG_MAINTAINER_EMAIL</code>.`
			if n := strings.Count(c.HTML.s, phpTip); n != 1 {
				t.Fatalf("PHP's tip is in the mail %d times", n)
			}
			if want := strings.Replace(c.HTML.s, phpTip, goTip, 1); m.HTML != want {
				t.Errorf("html differs\n got: %q\nwant: %q", m.HTML, want)
			}
		})
	}
}

// renderError is ErrorOccurred as PHP's mailable tests build it.
func renderError(t *testing.T, app, message, trace string) Message {
	t.Helper()
	site := goldenSite(t)
	site.AppName = app
	return ErrorOccurred(site, Address{Email: "to@example.com"}, ErrorReport{
		Level: "ERROR", Message: message, Trace: trace, At: time.Date(2026, 1, 15, 10, 30, 0, 0, time.UTC),
	})
}

func wantAll(t *testing.T, s string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(s, p) {
			t.Errorf("lacks %q:\n%s", p, s)
		}
	}
}

func TestErrorOccurredMail_ErrorOccurredMailable_RendersWithAllFields(t *testing.T) {
	m := renderError(t, "Klog", "Something went wrong", "#0 /app/test.php(10): doSomething()")
	wantAll(t, m.HTML, "Something went wrong", "ERROR", "2026-01-15 10:30:00 UTC",
		"#0 /app/test.php(10): doSomething()", "Stack Trace")
}

func TestErrorOccurredMail_ErrorOccurredMailable_RendersWithoutStackTrace(t *testing.T) {
	m := renderError(t, "Klog", "A simple error", "")
	wantAll(t, m.HTML, "A simple error")
	if strings.Contains(m.HTML, "Stack Trace") {
		t.Errorf("a trace block without a trace:\n%s", m.HTML)
	}
}

func TestErrorOccurredMail_ErrorOccurredMailable_IncludesAppNameInSubject(t *testing.T) {
	wantAll(t, renderError(t, "TestApp", "Test error", "").Subject, "[TestApp]")
}

func TestErrorOccurredMail_ErrorOccurredMailable_TruncatesLongErrorMessagesInSubject(t *testing.T) {
	if s := renderError(t, "Klog", strings.Repeat("x", 200), "").Subject; len(s) >= 120 {
		t.Errorf("subject of %d bytes: %q", len(s), s)
	}
}

func TestErrorOccurredMail_ErrorOccurredMailable_IncludesForwardingNoticeForUnknownRecipients(t *testing.T) {
	wantAll(t, renderError(t, "MyKlog", "Test error", "").HTML, "If you are not the owner of MyKlog",
		"please forward this", "a recipient for errors can be specified")
}

func TestLimit_MatchesPHP(t *testing.T) {
	var g struct {
		Cases []struct {
			Case string `json:"case"`
			In   gstr   `json:"in"`
			Out  gstr   `json:"out"`
		} `json:"cases"`
	}
	loadGolden(t, "str_limit.json", &g)
	if len(g.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range g.Cases {
		if got := limit(c.In.s, 80); got != c.Out.s {
			t.Errorf("%s: %q, want %q", c.Case, got, c.Out.s)
		}
	}
}

// TestWidthTable_MatchesPHP: width_table.go is the golden's, so a regenerated
// golden that is not followed by `go generate ./internal/mail` fails here.
func TestWidthTable_MatchesPHP(t *testing.T) {
	var g struct {
		Wide [][2]rune `json:"wide"`
	}
	loadGolden(t, "strwidth.json", &g)
	if !reflect.DeepEqual(g.Wide, wideRanges) {
		t.Error("width_table.go differs from the golden: go generate ./internal/mail")
	}
}

// TestSendError_MailedMatchesPHP: PHP's cut of a mail server's reply and of
// an unusable address, on the parts Go's texts share.
func TestSendError_MailedMatchesPHP(t *testing.T) {
	var g goldenErrorMail
	loadGolden(t, "error_mail.json", &g)

	refused := &SendError{&textproto.Error{Code: 550, Msg: "5.1.1 <private@example.test>: refused"}}
	got := refused.Mailed()
	if !strings.Contains(got, "550") || strings.Contains(got, "private") {
		t.Errorf("mailed %q", got)
	}
	if !strings.HasSuffix(got, inServerLog) || !strings.HasSuffix(g.Cleaned.RefusedRecipient.Mailed, inServerLog) {
		t.Errorf("both end %q: Go %q, PHP %q", inServerLog, got, g.Cleaned.RefusedRecipient.Mailed)
	}
	unusable := &AddressError{Address: "name(note)@example.test"}
	if !errors.Is(unusable, ErrAddress) || !strings.Contains(unusable.Error(), "name(note)") {
		t.Errorf("error %q", unusable.Error())
	}
	for _, s := range []string{unusable.Mailed(), g.Cleaned.UnusableAddress.Mailed} {
		if !strings.Contains(s, `"[address]"`) || strings.Contains(s, "name(note)") {
			t.Errorf("mailed %q", s)
		}
	}
	garbled := &SendError{textproto.ProtocolError("short response: private text")}
	if m := garbled.Mailed(); strings.Contains(m, "private") || !strings.HasSuffix(m, inServerLog) {
		t.Errorf("mailed %q", m)
	}
}
