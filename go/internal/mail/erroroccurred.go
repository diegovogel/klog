package mail

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/sanitize"
)

// ErrorReport is what one error mail says.
type ErrorReport struct {
	Level   string // Monolog's name of the level: Error, Critical ...
	Message string
	Trace   string // empty (or "0", as Blade's @if reads it): no trace block
	At      time.Time
}

// ErrorOccurred is PHP's ErrorOccurred mailable and its view
// (emails/error-occurred.blade.php), sent to a bare address. It is built
// here, not from a template: html/template escapes quotes and "+" as PHP's
// e() does not.
func ErrorOccurred(site Site, to Address, r ErrorReport) Message {
	escape := func(s string) string { return sanitize.Escape(s).String() }
	app, url := escape(site.AppName), escape(site.siteURL())

	var b strings.Builder
	b.WriteString(`<!DOCTYPE html>
<html>
<head>
    <meta charset="utf-8">
</head>
<body style="font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif; max-width: 600px; margin: 0 auto; padding: 20px;">
<p style="background: #fef3c7; border: 1px solid #f59e0b; padding: 12px; border-radius: 4px; font-size: 13px;">
    <strong>If you are not the owner of ` + app + ` (` + url + `), please forward this
        to
        them.</strong><br>
    <em>Tip: a recipient for errors can be specified on the Settings page or with <code>KLOG_MAINTAINER_EMAIL</code>.</em>
</p>

<h2 style="color: #dc2626;">` + escape(r.Level) + ` in ` + app + `</h2>

<p><strong>Time:</strong> ` + r.At.UTC().Format("2006-01-02 15:04:05 MST") + `</p>
<p><strong>Message:</strong></p>
<pre style="background: #f3f4f6; padding: 12px; border-radius: 4px; overflow-x: auto; white-space: pre-wrap;">` + escape(r.Message) + `</pre>

`)
	if r.Trace != "" && r.Trace != "0" {
		b.WriteString(`    <p><strong>Stack Trace:</strong></p>
    <pre style="background: #f3f4f6; padding: 12px; border-radius: 4px; overflow-x: auto; white-space: pre-wrap; font-size: 12px;">` + escape(r.Trace) + `</pre>
`)
	}
	b.WriteString(`
<hr style="border: none; border-top: 1px solid #e5e7eb; margin: 20px 0;">
<p style="color: #6b7280; font-size: 12px;">
    Sent from ` + app + ` at ` + url + `
</p>
</body>
</html>
`)
	return Message{From: site.From, To: to, Subject: errorSubjectPrefix(site.AppName) + limit(oneLine(r.Message), 80), HTML: b.String()}
}

// errorSubjectPrefix starts every error mail's subject.
func errorSubjectPrefix(appName string) string { return "[" + appName + "] Error: " }

// IsErrorOccurred reports whether m is an error mail of the app named
// appName.
func IsErrorOccurred(m Message, appName string) bool {
	return strings.HasPrefix(m.Subject, errorSubjectPrefix(appName))
}

// oneLine puts a space for each CR and LF, which a header cannot hold, and
// "?" for each byte that is not UTF-8.
func oneLine(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b.WriteByte('?')
		case r == '\r' || r == '\n':
			b.WriteByte(' ')
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}
