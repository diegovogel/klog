package web

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"
)

// logWriter records what the request answered, for the request log.
type logWriter struct {
	inner  http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
	// writeErr is the first write to the connection that failed: the client
	// went away.
	writeErr error
}

// note keeps a write's failure, unless the handler caused it (a body where
// none may be, or past the declared length).
func (l *logWriter) note(err error) {
	if err != nil && l.writeErr == nil && !errors.Is(err, http.ErrBodyNotAllowed) && !errors.Is(err, http.ErrContentLength) {
		l.writeErr = err
	}
}

func (l *logWriter) Header() http.Header         { return l.inner.Header() }
func (l *logWriter) Unwrap() http.ResponseWriter { return l.inner }

func (l *logWriter) WriteHeader(code int) {
	if !l.wrote {
		l.wrote, l.status = true, code
	}
	l.inner.WriteHeader(code)
}

func (l *logWriter) Write(p []byte) (int, error) {
	if !l.wrote {
		l.WriteHeader(http.StatusOK)
	}
	n, err := l.inner.Write(p)
	l.bytes += int64(n)
	l.note(err)
	return n, err
}

func (l *logWriter) ReadFrom(r io.Reader) (int64, error) {
	if !l.wrote {
		l.WriteHeader(http.StatusOK)
	}
	var n int64
	var err error
	if rf, ok := l.inner.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(r)
	} else {
		n, err = io.Copy(struct{ io.Writer }{l.inner}, r)
	}
	l.bytes += n
	return n, err
}

// FlushError records the implied 200, then flushes.
func (l *logWriter) FlushError() error {
	if !l.wrote {
		l.WriteHeader(http.StatusOK)
	}
	err := http.NewResponseController(l.inner).Flush()
	l.note(err)
	return err
}

// logRequest writes the one INFO record of a request (section 10). Errors
// were logged where they happened; expected outcomes such as 404, 419 or a
// failed form are not errors.
func (s *Server) logRequest(l *logWriter, rq *Request, start time.Time) {
	status := l.status
	if !l.wrote {
		status = http.StatusOK
	}
	attrs := []slog.Attr{
		slog.String("method", rq.R.Method),
		slog.Int("status", status),
		slog.Int64("bytes", l.bytes),
		slog.Duration("duration", s.d.Now().Sub(start)),
	}
	// A path a row matches logs the row's pattern, never the path: a path
	// value can be a secret (the invite token of /invites/{token}).
	if pattern, ok := s.logPattern(rq); ok {
		attrs = append(attrs, slog.String("route", pattern))
	} else {
		attrs = append(attrs, slog.String("path", unmatchedPath(rq.R.URL.Path)))
	}
	if rq.User != nil {
		attrs = append(attrs, slog.Int64("user", rq.User.ID))
	} else if rq.st.signedOut != 0 {
		attrs = append(attrs, slog.Int64("user", rq.st.signedOut))
	}
	s.d.Logger.LogAttrs(rq.R.Context(), slog.LevelInfo, "request", attrs...)
}

// logPattern is the pattern of the row that ran, or else of a row the path
// matches with any method: the 503 of maintenance, a 405, OPTIONS, a 413
// and the other answers that come before a row runs leave rq.Route nil.
// This only names the request better: secrecy does not depend on it, as
// any path without a pattern is logged through unmatchedPath.
func (s *Server) logPattern(rq *Request) (string, bool) {
	if rq.Route != nil {
		return rq.Route.Pattern, true
	}
	r := trimTrailingSlashes(rq.R)
	for _, v := range verbs {
		probe := *r
		probe.Method = v
		if h, _ := s.mux.Handler(&probe); isRow(h) {
			return h.(*rowHandler).route.Pattern, true
		}
	}
	return "", false
}

// unmatchedPath is what the log keeps of a path that no row matches: the
// first segment of the cleaned path, and "/..." when more follow, so a
// secret in a later segment (/invites//{token}, /x/../invites/{token},
// /invites/{token}/x) is never logged.
func unmatchedPath(p string) string {
	first, rest, _ := strings.Cut(path.Clean("/" + p)[1:], "/")
	if rest == "" {
		return "/" + first
	}
	return "/" + first + "/..."
}
