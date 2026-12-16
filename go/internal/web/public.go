package web

import (
	"io/fs"
	"net/http"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/web/static"
)

// publicFile serves a file nginx served from public/, with what the parity
// target's php -S sends: Content-Type and Content-Length, no security
// headers (2.1). dispatch sends only existing files here; any other path
// under these patterns (a trailing slash, a missing icon) is the app's 404.
func (s *Server) publicFile(w http.ResponseWriter, rq *Request) error {
	name := strings.TrimPrefix(rq.R.URL.Path, "/")
	b, err := fs.ReadFile(s.d.Public, name)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", static.ContentType(name))
	h.Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(b)
	return err
}
