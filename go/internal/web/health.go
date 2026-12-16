package web

import "net/http"

// health is the /up route of bootstrap/app.php (registered only when
// KLOG_HEALTH_CHECK is on): the framework's health-up page. Laravel
// dispatches DiagnosingHealth, which has no listener in the app, so no
// exception is ever reported.
func (s *Server) health(w http.ResponseWriter, rq *Request) error {
	page := HealthPage{AppName: s.d.Config.AppName, RenderedMs: s.d.Now().Sub(rq.Now).Milliseconds()}
	return s.render(w, rq, http.StatusOK, "health-up", page)
}
