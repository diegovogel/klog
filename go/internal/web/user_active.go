package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/validate"
)

// stepUserActive is EnsureUserActive: a deactivated user, or a session
// signed in before the user's latest revocation (auth.Stale), is logged
// out of this device only (logoutCurrentDevice: remember_token is NOT
// cycled, so the remember cookie of the device that revoked the others
// keeps working), the session invalidated with a new token, and sent to
// /login with auth.failed on email, two_factor_remember forgotten and
// klog_remember forgotten when the request sent one. JSON requests get the
// same redirect. The user is the row stepSession or the remember cookie
// loaded. A Go session always carries its epoch, so the pre-epoch
// auth.created_at fallback is not ported.
func (s *Server) stepUserActive(w http.ResponseWriter, rq *Request) error {
	if rq.User == nil || !auth.Stale(rq.Session, *rq.User) {
		return nil
	}
	if err := s.d.Sessions.Invalidate(rq.R.Context(), rq.Session); err != nil {
		return err
	}
	rq.User = nil
	var e validate.Errors
	e.Add("email", auth.ErrFailed.Error())
	rq.Session.FlashErrors("default", e)
	s.forgetAuthCookies(w, rq)
	if err := s.redirect(w, rq, "/login"); err != nil {
		return err
	}
	return errAnswered
}
