package web

import (
	"io"
	"net/http"
)

// ProbeRow is the stand-in for GET / until phase 5 builds the feed: a
// Member GET row at /probe answering 200 "probe ok", so a test sees the
// whole Member pipeline (auth, user-active, two-factor) pass or redirect.
func ProbeRow() Route {
	return Route{Method: http.MethodGet, Pattern: "/probe", Access: Member, Handle: func(w http.ResponseWriter, _ *Request) error {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.WriteHeader(http.StatusOK)
		_, err := io.WriteString(w, "probe ok")
		return err
	}}
}
