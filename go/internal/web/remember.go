package web

import "net/http"

// resolveRemember is SessionGuard::user's recaller fallback: with no user
// from the session, a klog_remember cookie may sign one in (architecture
// 5.3). Laravel resolves it lazily, in the auth, throttle and guest
// middleware, all after ValidateCsrfToken, and at most once a request
// (recallAttempted), so stepAuth, stepThrottle and stepGuest call it and it
// never runs in stepSession or on a Static or Public row. Phase 4 (S6)
// fills in the cookie check.
func (s *Server) resolveRemember(_ http.ResponseWriter, rq *Request) error {
	if rq.st.rememberTried || rq.User != nil || rq.Route.Access < Guest {
		return nil
	}
	rq.st.rememberTried = true
	return nil
}
