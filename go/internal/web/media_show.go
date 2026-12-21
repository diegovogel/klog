package web

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"syscall"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/web/static"
)

// showMedia is MediaController@show: the live row with this filename (the
// lowest id when several share it, as firstOrFail reads them), then its
// file from the media folder as a private, inline file response with
// ranges (static.ServeContent). Any signed-in member may fetch any media,
// as in PHP.
//
// A miss is firstOrFail's 404, which names the model and no key. A file
// that is missing, is not a regular file (a FIFO included), lies behind a
// folder the server may not search, or lies outside the media folder (a
// symlink, an absolute path or one with "..", which the media root
// refuses) is abort_unless's 404; a file the server may not read is a 500,
// as BinaryFileResponse throws for it. Register row D77: PHP answers a path
// naming a folder or holding ".." with a 500 and follows a symlink out of
// the folder; Go's 404 there is accepted, since nothing writes such a row.
func (s *Server) showMedia(w http.ResponseWriter, rq *Request) error {
	m, ok, err := store.MediaByFilename(rq.R.Context(), s.d.DB.Read(), rq.PathValue("filename"))
	if err != nil {
		return err
	}
	if !ok {
		return modelNotFoundNoKey("media")
	}
	// O_NONBLOCK, or a FIFO at the path would block the open until a writer
	// came; it changes nothing for a regular file, and the IsRegular check
	// below turns the FIFO into PHP's 404.
	f, err := s.d.Media.OpenFile(m.Path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if missingMediaFile(err) || (errors.Is(err, fs.ErrPermission) && !s.mediaStats(m.Path)) {
			return &HTTPError{Status: http.StatusNotFound}
		}
		return err
	}
	defer f.Close()
	// Size and time come from the opened file, never a second lookup by
	// name.
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &HTTPError{Status: http.StatusNotFound}
	}
	contentType := "application/octet-stream"
	if c, ok := media.Lookup(m.MimeType); ok {
		contentType = c.Value
	}
	static.ServeContent(w, rq.R, f, info.Size(), static.FileOptions{
		ContentType:  contentType,
		CacheControl: "private",
		Disposition:  inlineDisposition(m.OriginalFilename),
		ModTime:      info.ModTime(),
	})
	return nil
}

// missingMediaFile reports whether opening a media path failed the way
// $disk->exists() answers false (no such file, a path through a file, a
// symlink loop, a name too long), or because the name leads out of the
// media folder, which os.Root refuses where PHP's disk would follow it. Any
// other failure is a 500, except a permission error on a path that cannot
// even be stat'ed (showMedia).
//
// os.Root's refusal has no exported error, so it is known by its text;
// TestMediaShow_SymlinkOutsideRootIs404 fails if that text changes.
func missingMediaFile(err error) bool {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENAMETOOLONG) {
		return true
	}
	var pe *fs.PathError
	return errors.As(err, &pe) && pe.Err.Error() == "path escapes from parent"
}

// mediaStats reports whether the media path can be stat'ed. A permission
// error from the open is PHP's 404 when it comes from a folder on the way
// that the server may not search (is_file is false, so exists() is), and a
// 500 when the file itself is there but unreadable.
func (s *Server) mediaStats(path string) bool {
	_, err := s.d.Media.Stat(path)
	return err == nil
}

// dispositionControls are the bytes PHP's controller turns into spaces
// before quoting the name: CR and LF, which PHP's header() refuses, and
// NUL, which net/http would send raw (it maps only CR and LF). Register
// row D76.
var dispositionControls = strings.NewReplacer("\r", " ", "\n", " ", "\x00", " ")

// dispositionQuote is addcslashes($name, '"\\'): a backslash before each
// quote and backslash, every other byte raw.
var dispositionQuote = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// inlineDisposition is the controller's Content-Disposition:
// inline; filename="<name>", the name's controls turned into spaces, then
// quoted.
func inlineDisposition(name string) string {
	return `inline; filename="` + dispositionQuote.Replace(dispositionControls.Replace(name)) + `"`
}
