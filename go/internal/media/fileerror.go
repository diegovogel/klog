package media

import (
	"errors"
	"io/fs"
	"os"
)

// fileError is a failed step of an upload. Its text names the paths, and the
// session when there is one, for the log. The mail names neither, so that one
// cause is one error mail (D143).
type fileError struct {
	what    string
	session string // " (upload session ID)", or ""
	err     error
}

func (e *fileError) Error() string { return "media: " + e.what + e.session + ": " + e.err.Error() }

func (e *fileError) Unwrap() error { return e.err }

// Mailed is the form mail.ErrorHandler mails.
func (e *fileError) Mailed() string { return "media: " + e.what + ": " + mailedCause(e.err) }

// mailedCause is err's own mailed form, else the operation and cause of a path
// or link error.
func mailedCause(err error) string {
	var own interface{ Mailed() string }
	var link *os.LinkError
	var path *fs.PathError
	switch {
	case errors.As(err, &own):
		return own.Mailed()
	case errors.As(err, &link):
		return link.Op + ": " + link.Err.Error()
	case errors.As(err, &path):
		return path.Op + ": " + path.Err.Error()
	}
	return err.Error()
}

// sessionError is a fileError of one upload session.
func sessionError(what string, err error, id string) error {
	return &fileError{what: what, session: " (upload session " + id + ")", err: err}
}
