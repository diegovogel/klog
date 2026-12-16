package web

import "net/http"

// stepUserActive is EnsureUserActive: a deactivated user, or a session
// older than the user's epoch, is logged out to the login page. A
// pass-through until phase 4 (S6) ports it.
func (s *Server) stepUserActive(http.ResponseWriter, *Request) error { return nil }
