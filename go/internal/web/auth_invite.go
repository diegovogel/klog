package web

import "net/http"

// showInvite is InviteController::show. Phase 4 (S8) ports it.
func (s *Server) showInvite(http.ResponseWriter, *Request) error { return ErrNotPorted }

// acceptInvite is InviteController::accept with AcceptInviteRequest. Phase 4
// (S8) ports it.
func (s *Server) acceptInvite(http.ResponseWriter, *Request) error { return ErrNotPorted }
