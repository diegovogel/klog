package mail

import (
	"context"
	"log/slog"
	"time"
)

// Log is the log transport (KLOG_MAIL_TRANSPORT=log, Laravel's log mailer):
// it writes each whole message, headers and body, as one debug record
// marked mail_transport=log, so a developer can read 2FA codes and invite
// links from the log.
type Log struct {
	l   *slog.Logger
	now func() time.Time
}

// NewLog returns the log sender writing to l. now stamps the record and
// the Date header; nil leaves both out.
func NewLog(l *slog.Logger, now func() time.Time) *Log {
	return &Log{l: l, now: now}
}

// Send writes m as one record. The record goes straight to the handler, so
// KLOG_LOG_LEVEL never filters it (Laravel's default LOG_LEVEL is debug, so
// PHP always shows it). Its attributes are named so that the logger's
// redaction by key (password, token, code ...) leaves them alone: the code
// in the body is what the record is for.
func (s *Log) Send(ctx context.Context, m Message) error {
	var t time.Time
	if s.now != nil {
		t = s.now()
	}
	e, err := buildEnvelope(m, Address{}, headerOptions{date: t, fromOptional: true})
	if err != nil {
		return err
	}
	r := slog.NewRecord(t, slog.LevelDebug, "mail", 0)
	r.AddAttrs(
		slog.String("mail_transport", "log"),
		slog.String("to", e.to.Address),
		slog.String("subject", clean(m.Subject)),
		slog.String("message", e.text()),
	)
	return s.l.Handler().Handle(ctx, r)
}
