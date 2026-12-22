package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/validate"
)

// checkURL is GET /url-check (UrlCheckController@check): whether the clipping
// form's URL answers. netguard refuses anything not on the public internet. A
// failed check says nothing of why, and logs nothing.
func (s *Server) checkURL(w http.ResponseWriter, rq *Request) error {
	v := validate.New(rq.Input)
	v.Field("url", validate.Required, validate.URL("http", "https"), validate.Max(2048))
	if errs := v.Errors(); !errs.Empty() {
		return &ValidationError{Bag: "default", Errors: errs}
	}
	url, _ := rq.Input.String("url")
	status, err := s.d.Net.Probe(rq.R.Context(), url)
	var reason any
	switch {
	case err != nil:
		status, reason = 0, "unreachable"
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusProxyAuthRequired:
		reason = "auth"
	case status < 200 || status >= 300:
		reason = "unreachable"
	}
	return s.json(w, http.StatusOK, jsonObject{{"ok", reason == nil}, {"status", status}, {"reason", reason}})
}
