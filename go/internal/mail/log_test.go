package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMailLog_HasWholeMessage: the log transport writes the headers and the
// whole body, code included, as one debug record that an info threshold and
// the logger's redaction by key (as app.NewLogger's) both leave alone.
func TestMailLog_HasWholeMessage(t *testing.T) {
	var buf bytes.Buffer
	redact := func(groups []string, a slog.Attr) slog.Attr {
		if slices.Contains([]string{"password", "token", "code", "secret"}, strings.ToLower(a.Key)) {
			return slog.String(a.Key, "[redacted]")
		}
		return a
	}
	l := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: redact}))
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

	site := goldenSite(t)
	site.From = Address{} // KLOG_MAIL_FROM is optional with the log transport
	m, err := TwoFactorCode(site, Address{Name: "Ada", Email: "ada@example.com"}, "012345", 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewLog(l, func() time.Time { return now }).Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("%v: %s", err, buf.Bytes())
	}
	if rec["level"] != "DEBUG" || rec["msg"] != "mail" || rec["mail_transport"] != "log" || rec["to"] != "ada@example.com" ||
		rec["subject"] != m.Subject {
		t.Errorf("record %v", rec)
	}
	msg, _ := rec["message"].(string)
	for _, want := range []string{`To: "Ada" <ada@example.com>` + "\r\n", "Subject: =?utf-8?q?", "Date: Wed, 16 Dec 2026 12:00:00 +0000\r\n",
		"Content-Type: text/html; charset=utf-8\r\n\r\n" + m.HTML} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "From:") || !strings.Contains(msg, "012345") {
		t.Errorf("message %q", msg)
	}
}
