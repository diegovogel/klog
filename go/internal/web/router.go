package web

import "net/http"

// buildMux registers each row's pipeline under "METHOD PATTERN". This is
// the only file that calls ServeMux.Handle* (2.9).
func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	for i := range s.routes {
		r := &s.routes[i]
		mux.Handle(r.Method+" "+r.Pattern, &rowHandler{s: s, route: r, steps: s.steps(r)})
	}
	return mux
}
