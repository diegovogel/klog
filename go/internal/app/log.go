package app

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"

	"github.com/diegovogel/klog/internal/secret"
)

// redactedKeys are attribute names whose value is never logged
// (architecture 10). secret.Value attributes redact themselves.
var redactedKeys = []string{
	"password", "password_confirmation", "current_password", "_token", "token", "code", "recovery_code",
	"secret", "cookie", "authorization",
}

// NewLogger is the JSON logger to w (stderr in production) behind the
// redacting handler.
func NewLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(redactHandler{Handler: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr})})
}

func redactAttr(_ []string, a slog.Attr) slog.Attr {
	if slices.Contains(redactedKeys, strings.ToLower(a.Key)) {
		return slog.String(a.Key, secret.Redacted)
	}
	return a
}

// redactHandler applies redactAttr inside groups too: ReplaceAttr is not
// called on a group's own key, so a group named "password" would otherwise
// print its members. A group opened with WithGroup is a group too: once one
// of those has a redacted name, every attribute under it is redacted.
type redactHandler struct {
	slog.Handler
	inRedacted bool
}

func (h redactHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(h.redact(a))
		return true
	})
	return h.Handler.Handle(ctx, out)
}

func (h redactHandler) WithAttrs(as []slog.Attr) slog.Handler {
	red := make([]slog.Attr, len(as))
	for i, a := range as {
		red[i] = h.redact(a)
	}
	return redactHandler{h.Handler.WithAttrs(red), h.inRedacted}
}

func (h redactHandler) WithGroup(name string) slog.Handler {
	return redactHandler{h.Handler.WithGroup(name), h.inRedacted || slices.Contains(redactedKeys, strings.ToLower(name))}
}

func (h redactHandler) redact(a slog.Attr) slog.Attr {
	if h.inRedacted {
		return slog.String(a.Key, secret.Redacted)
	}
	return redactGroup(a)
}

func redactGroup(a slog.Attr) slog.Attr {
	if slices.Contains(redactedKeys, strings.ToLower(a.Key)) {
		return slog.String(a.Key, secret.Redacted)
	}
	if a.Value.Kind() == slog.KindGroup {
		members := a.Value.Group()
		red := make([]any, len(members))
		for i, m := range members {
			red[i] = redactGroup(m)
		}
		return slog.Group(a.Key, red...)
	}
	return a
}
