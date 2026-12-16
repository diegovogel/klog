package web

import "net/http"

// showChallenge is TwoFactorChallengeController::show. Phase 4 (S7) ports it.
func (s *Server) showChallenge(http.ResponseWriter, *Request) error { return ErrNotPorted }

// verifyChallenge is TwoFactorChallengeController::verify with
// TwoFactorChallengeRequest. Phase 4 (S7) ports it.
func (s *Server) verifyChallenge(http.ResponseWriter, *Request) error { return ErrNotPorted }

// resendCode is TwoFactorChallengeController::resend. Phase 4 (S7) ports it.
func (s *Server) resendCode(http.ResponseWriter, *Request) error { return ErrNotPorted }
