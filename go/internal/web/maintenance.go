package web

import (
	"io/fs"
	"net/url"
	"strings"
)

// maintenanceMarker is the file `klog maintenance on` writes in the data
// folder (8.4).
const maintenanceMarker = "maintenance"

func (s *Server) inMaintenance() bool {
	_, err := s.d.Data.Stat(maintenanceMarker)
	return err == nil
}

// maintenanceExempt is PreventRequestsDuringMaintenance's except list,
// matched as Request::is() matches it, against decodedPath() (the trimmed
// path, rawurldecoded): 'assets/*' (bootstrap/app.php) and the health
// route when it is registered.
func (s *Server) maintenanceExempt(raw string) bool {
	p := laravelPath(raw)
	if d, err := url.PathUnescape(p); err == nil {
		p = d
	}
	return strings.HasPrefix(p, "assets/") || (s.d.Config.HealthCheck && p == "up")
}

// isPublicFile reports whether path names a file nginx served from public/:
// one of the table's public names, exactly, that exists in Deps.Public.
func (s *Server) isPublicFile(path string) bool {
	name, ok := strings.CutPrefix(path, "/")
	if !ok {
		return false
	}
	if dir, base, nested := strings.Cut(name, "/"); nested {
		if dir != "icons" || base == "" || strings.Contains(base, "/") {
			return false
		}
	} else {
		known := false
		for _, p := range publicFiles {
			known = known || p == path
		}
		if !known {
			return false
		}
	}
	info, err := fs.Stat(s.d.Public, name)
	return err == nil && info.Mode().IsRegular()
}
