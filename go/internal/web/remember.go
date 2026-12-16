package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/auth"
)

// resolveRemember is SessionGuard::user's recaller fallback: with no user
// from the session, a klog_remember cookie may sign one in (architecture
// 5.3). Laravel resolves it lazily, in the auth, throttle and guest
// middleware, all after ValidateCsrfToken, and at most once a request
// (recallAttempted), so stepAuth, stepThrottle and stepGuest call it and it
// never runs in stepSession or on a Static or Public row.
//
// A cookie that fails a check signs nobody in and is left alone (no
// Set-Cookie), as userFromRecaller does. One that passes signs the session
// in at its row's epoch, rotating the session ID and CSRF token, and is
// re-issued only when it matched under a previous secret. A deactivated
// user is signed in too: the user-active step kicks it.
func (s *Server) resolveRemember(w http.ResponseWriter, rq *Request) error {
	if rq.st.rememberTried || rq.User != nil || rq.Route.Access < Guest {
		return nil
	}
	rq.st.rememberTried = true
	// PHP's falsy values ("" and "0") are not shaped like a cookie the app
	// issues, so ParseRemember, inside LoginByRemember, refuses them too.
	c, err := rq.R.Cookie(auth.RememberCookie)
	if err != nil {
		return nil
	}
	u, cycled, ok, err := s.d.Auth.LoginByRemember(rq.R.Context(), rq.Session, c.Value)
	if err != nil || !ok {
		return err
	}
	rq.User = &u
	if cycled != "" {
		http.SetCookie(w, s.d.Sessions.NewCookie(auth.RememberCookie, cycled, auth.RememberMaxAge, rq.HTTPS))
	}
	return nil
}
