package web

import "net/http"

// notPorted is the handler of every row a later phase ports.
func (s *Server) notPorted(http.ResponseWriter, *Request) error { return ErrNotPorted }
