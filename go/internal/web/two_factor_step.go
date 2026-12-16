package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/auth"
)

// stepTwoFactor is EnsureTwoFactorChallenge: a user with two-factor
// authentication confirmed goes to the challenge until this session passed
// it or a remembered device vouches for it (which then counts for the
// session, saved by Commit). The redirect is redirect()->route(), which
// stores no intended URL, so the challenge then lands on "/" unless an
// older intended URL is still in the session.
func (s *Server) stepTwoFactor(w http.ResponseWriter, rq *Request) error {
	u := rq.User
	if u == nil || !auth.TwoFactorEnabled(*u) || rq.Session.TwoFactorOK {
		return nil
	}
	// $request->cookie(...) and PHP's truthiness: an empty value, or "0",
	// is no cookie (CheckRememberedDevice refuses both).
	if c, err := rq.R.Cookie(auth.DeviceCookie); err == nil {
		ok, err := s.d.Auth.CheckRememberedDevice(rq.R.Context(), u.ID, c.Value)
		if err != nil {
			return err
		}
		if ok {
			rq.Session.TwoFactorOK = true
			return nil
		}
	}
	if err := s.redirect(w, rq, "/two-factor/challenge"); err != nil {
		return err
	}
	return errAnswered
}
