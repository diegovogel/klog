package web

import (
	"io"
	"log/slog"
	"net/http"
	"time"
)

// logWriter records what the request answered, for the request log.
type logWriter struct {
	inner  http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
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
	return http.NewResponseController(l.inner).Flush()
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
	// A matched row logs its pattern, never the path: a path value can be
	// a secret (the invite token of /invites/{token}).
	if rq.Route != nil {
		attrs = append(attrs, slog.String("route", rq.Route.Pattern))
	} else {
		attrs = append(attrs, slog.String("path", rq.R.URL.Path))
	}
	if rq.User != nil {
		attrs = append(attrs, slog.Int64("user", rq.User.ID))
	}
	s.d.Logger.LogAttrs(rq.R.Context(), slog.LevelInfo, "request", attrs...)
}
