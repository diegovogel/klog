package app

import (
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

// NewLogger is the JSON logger to w (stderr in production), redacting by
// key.
func NewLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: redactAttr}))
}

// redactAttr redacts an attribute whose key, or the name of any group
// around it, is a redacted key. slog calls it for every leaf attribute, with
// the names of the enclosing groups (slog.Group and WithGroup alike), but
// never for a group's own key: a group named "password" prints its members'
// keys with redacted values.
func redactAttr(groups []string, a slog.Attr) slog.Attr {
	redacted := func(k string) bool { return slices.Contains(redactedKeys, strings.ToLower(k)) }
	if redacted(a.Key) || slices.ContainsFunc(groups, redacted) {
		return slog.String(a.Key, secret.Redacted)
	}
	return a
}
