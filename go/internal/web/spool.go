package web

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"os"
	"strings"

	"github.com/diegovogel/klog/internal/validate"
)

// errPartTooLarge is PHP's UPLOAD_ERR_INI_SIZE: the part was over
// KLOG_UPLOAD_PART_MAX_SIZE and its bytes were discarded.
var errPartTooLarge = errors.New("the file exceeds the upload size limit")

// spoolOutput is what a part's bytes are written through, a variable for
// tests.
var spoolOutput = func(f *os.File) io.Writer { return f }

// writeErr keeps a failed write apart from a failed read of the body, which
// io.Copy's one error does not tell apart.
type writeErr struct {
	w   io.Writer
	err error
}

func (w *writeErr) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

// spoolError leaves the file's path out: it names the request's own folder,
// and a full disk is to be one error mail, not one per request.
func spoolError(what string, err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		err = path.Err
	}
	return fmt.Errorf("web: spool %s: %w", what, err)
}

// spoolPart writes a file part to <Deps.SpoolDir>/<request id>/<n>.part
// through the data root (2.5 step 3, 9.2); its SpoolName is that path
// without the leading "tmp/". A part over the part limit is discarded and
// its file holds the failed upload, as PHP keeps the field.
func (s *Server) spoolPart(rq *Request, p *multipart.Part, field, filename string) (*validate.UploadedFile, error) {
	st := rq.st
	f := &validate.UploadedFile{Field: field, ClientName: filename, ClientType: p.Header.Get("Content-Type")}
	if st.spoolDir == "" {
		id := make([]byte, 16)
		if _, err := io.ReadFull(s.d.Rand, id); err != nil {
			return nil, spoolError("id", err)
		}
		dir := strings.TrimPrefix(s.d.SpoolDir, "tmp/") + "/" + hex.EncodeToString(id)
		if err := s.d.Data.MkdirAll("tmp/"+dir, 0o700); err != nil {
			return nil, spoolError("folder", err)
		}
		st.spoolDir = dir
	}
	name := fmt.Sprintf("%s/%d.part", st.spoolDir, st.mp.fileParts)
	out, err := s.d.Data.OpenFile("tmp/"+name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, spoolError("file", err)
	}
	limit := s.d.Config.Uploads.PartMaxSize
	head := &headWriter{}
	dst := &writeErr{w: spoolOutput(out)}
	n, copyErr := io.Copy(dst, io.TeeReader(io.LimitReader(p, limit+1), head))
	closeErr := out.Close()
	if copyErr != nil {
		_ = s.d.Data.Remove("tmp/" + name)
		if dst.err != nil { // a full disk, not the client's body: a logged 500
			return nil, spoolError("file", dst.err)
		}
		return nil, partError(copyErr)
	}
	if closeErr != nil {
		_ = s.d.Data.Remove("tmp/" + name)
		return nil, spoolError("file", closeErr)
	}
	if n > limit {
		_ = s.d.Data.Remove("tmp/" + name)
		if err := discard(p); err != nil {
			return nil, err
		}
		f.Err = errPartTooLarge
		return f, nil
	}
	f.Size, f.Head, f.SpoolName = n, head.b, name
	return f, nil
}

// headWriter keeps the first 512 bytes written to it.
type headWriter struct{ b []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := 512 - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// removeSpool deletes the request's spool folder.
func (s *Server) removeSpool(st *reqState) {
	if st.spoolDir == "" {
		return
	}
	if err := s.d.Data.RemoveAll("tmp/" + st.spoolDir); err != nil {
		s.d.Logger.Warn("removing a request's spool folder", "folder", st.spoolDir, "error", err.Error())
	}
	st.spoolDir = ""
	for _, f := range st.files {
		f.SpoolName = ""
	}
}
