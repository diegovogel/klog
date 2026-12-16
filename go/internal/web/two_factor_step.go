package web

import "net/http"

// stepTwoFactor is EnsureTwoFactorChallenge: a user with two-factor
// authentication confirmed goes to the challenge until this session passed
// it or a remembered device vouches for it. A pass-through until phase 4
// (S7) ports it.
func (s *Server) stepTwoFactor(http.ResponseWriter, *Request) error { return nil }
