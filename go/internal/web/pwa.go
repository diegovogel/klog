package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/web/static"
)

// pwaManifest is the manifest.webmanifest closure of routes/web.php.
func (s *Server) pwaManifest(w http.ResponseWriter, _ *Request) error {
	h := w.Header()
	h.Set("Content-Type", static.PWAContentType)
	h.Set("Cache-Control", "no-cache, private")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(static.PWAManifest(s.d.Config.AppName))
	return err
}

// offline is the offline closure of routes/web.php.
func (s *Server) offline(w http.ResponseWriter, rq *Request) error {
	return s.render(w, rq, http.StatusOK, "offline", OfflinePage{Page: s.page(rq, "")})
}
