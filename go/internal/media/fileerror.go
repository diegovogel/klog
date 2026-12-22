package media

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
)

// fileError is a failed file operation of an upload. Its text leaves out the
// paths, which name the request, the session or the new file, so that one
// cause is one error mail; LogAttrs gives the log those.
type fileError struct {
	what  string
	err   error
	attrs []slog.Attr
}

func (e *fileError) Error() string { return "media: " + e.what + ": " + withoutPaths(e.err) }

func (e *fileError) Unwrap() error { return e.err }

// LogAttrs are what the log says beside the message.
func (e *fileError) LogAttrs() []slog.Attr {
	return append(slices.Clone(e.attrs), slog.String("detail", e.err.Error()))
}

// withoutPaths is the operation and cause of a path or link error.
func withoutPaths(err error) string {
	var link *os.LinkError
	var path *fs.PathError
	switch {
	case errors.As(err, &link):
		return link.Op + ": " + link.Err.Error()
	case errors.As(err, &path):
		return path.Op + ": " + path.Err.Error()
	}
	return err.Error()
}

// sessionError is a fileError of one upload session.
func sessionError(what string, err error, id string, attrs ...slog.Attr) error {
	return &fileError{what: what, err: err, attrs: append([]slog.Attr{slog.String("upload_id", id)}, attrs...)}
}
