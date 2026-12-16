package web

import (
	"bytes"
	"crypto/subtle"
	"io/fs"
	"net/http"

	"github.com/diegovogel/klog/internal/web/static"
)

// asset is AssetController::show (3.5): the current version only (compared
// in constant time) and an exact lookup in the scanned list. A miss is
// abort(404), whose response is never cacheable.
func (s *Server) asset(w http.ResponseWriter, rq *Request) error {
	version := rq.PathValue("version")
	if subtle.ConstantTimeCompare([]byte(version), []byte(s.manifest.Version())) != 1 {
		return &HTTPError{Status: http.StatusNotFound}
	}
	name, ok := s.manifest.Lookup(rq.PathValue("path"))
	if !ok {
		return &HTTPError{Status: http.StatusNotFound}
	}
	b, err := fs.ReadFile(s.d.Assets, name)
	if err != nil {
		return err
	}
	static.ServeContent(w, rq.R, bytes.NewReader(b), int64(len(b)), static.FileOptions{
		ContentType:  static.ContentType(name),
		CacheControl: static.AssetCacheControl,
		ModTime:      s.d.ModTime,
	})
	return nil
}
