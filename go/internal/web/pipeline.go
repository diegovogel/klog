package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// ServeHTTP runs the global steps of 2.2 in Laravel's order, then
// classifies the request and dispatches it to its row.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.inflight.Add(1)
	defer s.inflight.Done()
	start := s.d.Now()
	lw := &logWriter{inner: w}
	st := &reqState{raw: w, log: lw}
	rq := &Request{R: r, st: st, Now: start}
	st.rq = rq
	defer s.logRequest(lw, rq, start)
	defer s.release(st)
	defer s.recoverPanic(lw, rq)
	rq.R = withState(r, st)
	s.serve(lw, rq)
}

func (s *Server) recoverPanic(w *logWriter, rq *Request) {
	v := recover()
	if v == nil {
		return
	}
	if v == http.ErrAbortHandler {
		panic(v)
	}
	s.d.Logger.LogAttrs(rq.R.Context(), slog.LevelError, fmt.Sprint("panic: ", v),
		slog.String("route", routeLabel(rq)), slog.String("stack", string(debug.Stack())))
	if !w.wrote {
		s.respondError(w, rq, http.StatusInternalServerError, "Server Error", nil)
	}
}

func (s *Server) serve(w http.ResponseWriter, rq *Request) {
	r, st := rq.R, rq.st
	// ValidatePathEncoding: before maintenance, so /%FF is 400 there too.
	if !utf8.ValidString(r.URL.Path) {
		s.respondError(w, rq, http.StatusBadRequest, "Malformed URL.", nil)
		return
	}
	st.rawPath = rawPath(r)
	st.publicHit = s.isPublicFile(r.URL.Path)
	// Before the maintenance check: a reset between the two is seen by one.
	if s.d.Gate != nil {
		st.generation = s.d.Gate.Generation()
	}
	if !st.publicHit && !s.maintenanceExempt(st.rawPath) && config.InMaintenance(s.d.Data) {
		s.respondError(w, rq, http.StatusServiceUnavailable, "Service Unavailable", http.Header{"Retry-After": {"5"}})
		return
	}
	// ValidatePostSize compares CONTENT_LENGTH only.
	if r.ContentLength > s.d.Config.Uploads.MaxRequestSize {
		s.tooLarge(w, rq, msgPostTooLarge)
		return
	}
	// A body without Content-Length is held to the same bound as it is
	// read (2.5): nginx gave PHP-FPM the length of every body it buffered.
	st.unread = r.ContentLength < 0 && r.Body != nil && r.Body != http.NoBody
	if !st.publicHit {
		setSecurityHeaders(w.Header())
	}
	rq.R = trimTrailingSlashes(rq.R)
	if !st.publicHit {
		if err := s.readEarly(rq); err != nil {
			s.fail(w, rq, err)
			return
		}
	}
	s.dispatch(w, rq)
}

// trimTrailingSlashes matches Laravel's rtrim($pathInfo, '/') ?: '/'
// (UriValidator), which trims the raw path before decoding it: an encoded
// slash at the end stays (on a shallow copy of the request).
func trimTrailingSlashes(r *http.Request) *http.Request {
	ep := r.URL.EscapedPath()
	trimmed := strings.TrimRight(ep, "/")
	if trimmed == ep {
		return r
	}
	if trimmed == "" {
		trimmed = "/"
	}
	p, err := url.PathUnescape(trimmed)
	if err != nil {
		return r
	}
	r2 := *r
	u := *r.URL
	u.Path, u.RawPath = p, ""
	if u.EscapedPath() != trimmed {
		u.RawPath = trimmed
	}
	r2.URL = &u
	return &r2
}

// rawPath is the escaped path the client sent, as Symfony's getPathInfo
// keeps it (Request::path() prints it in the 404 and 405 messages).
func rawPath(r *http.Request) string {
	if strings.HasPrefix(r.RequestURI, "/") {
		p, _, _ := strings.Cut(r.RequestURI, "?")
		return p
	}
	return r.URL.EscapedPath()
}

// laravelPath is Request::path(): the raw path trimmed of slashes, "/" for
// the root.
func laravelPath(raw string) string {
	if p := strings.Trim(raw, "/"); p != "" {
		return p
	}
	return "/"
}

// readEarly is what PHP did with the input before routing (2.2 step 8): it
// parsed a urlencoded or JSON body at startup, TrimStrings counted the keys
// of the query and of that body (a multipart body's are counted as its
// parts are read, 2.5), and Symfony read a POST's _method while routing.
// The body read here is reused by the body step.
func (s *Server) readEarly(rq *Request) error {
	keys := validate.KeyBytes(query(rq.R))
	kind := bodyKindOf(rq.R)
	if kind == formBody || kind == jsonBody {
		body, err := s.readBody(rq, kind)
		if err != nil {
			return err
		}
		rq.st.form = &body
		keys += validate.KeyBytes(body)
	}
	if keys > validate.MaxKeyBytes {
		return errKeysTooLarge
	}
	if rq.R.Method == http.MethodPost && rq.st.form != nil {
		s.overrideMethod(rq)
	}
	return nil
}

// overrideMethod is the fixed _method rule (D22): only on a POST, only from
// a urlencoded or JSON body (never the query string or a multipart part),
// and only PATCH, PUT or DELETE.
func (s *Server) overrideMethod(rq *Request) {
	if v, ok := rq.st.form.Get("_method"); ok {
		if m, ok := validate.OverrideMethod(v); ok {
			r2 := *rq.R
			r2.Method = m
			rq.R = &r2
		}
	}
}

// verbs is Router::$verbs, the order of Allow lists.
var verbs = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}

// dispatch classifies with mux.Handler (2.2 step 9) and runs the row, or
// answers 404, 405 or the OPTIONS list as AbstractRouteCollection does.
// An existing public file is served for any method, as the parity
// target's php -S serves it; the public-file rows are not Laravel routes,
// so they never match a missing file and never add to an Allow list.
func (s *Server) dispatch(w http.ResponseWriter, rq *Request) {
	r := rq.R
	// Only a multipart body on a Laravel row is read by the row's steps,
	// which drain what they leave before the response. Any other body
	// without Content-Length is drained here, before a 404, a 405 or a
	// row that reads no body answers, as ValidatePostSize answered it
	// before routing (2.5 step 4).
	if rq.st.unread && !s.rowReadsBody(rq) && s.drainUnread(rq.st) {
		s.tooLarge(w, rq, msgPostTooLarge)
		return
	}
	if rq.st.publicHit && r.Method != http.MethodGet && r.Method != http.MethodHead {
		if err := s.publicFile(w, rq); err != nil {
			s.fail(w, rq, err)
		}
		return
	}
	if h, _ := s.mux.Handler(r); isRow(h) && (rq.st.publicHit || !isPublicRow(h)) {
		s.mux.ServeHTTP(w, r)
		return
	}
	if assetsRouteMatches(r) {
		// AssetController's exact lookup misses: abort(404).
		s.fail(w, rq, &HTTPError{Status: http.StatusNotFound})
		return
	}
	var allowed []string
	for _, v := range verbs {
		if v == r.Method {
			continue
		}
		probe := *r
		probe.Method = v
		if h, _ := s.mux.Handler(&probe); isRow(h) && !isPublicRow(h) || assetsRouteMatches(&probe) {
			allowed = append(allowed, v)
		}
	}
	path := laravelPath(rq.st.rawPath)
	switch {
	case len(allowed) == 0:
		s.fail(w, rq, &HTTPError{Status: http.StatusNotFound, Message: "The route " + path + " could not be found."})
	case r.Method == http.MethodOptions:
		h := w.Header()
		h.Set("Allow", strings.Join(allowed, ","))
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-cache, private")
		w.WriteHeader(http.StatusOK)
	default:
		list := strings.Join(allowed, ", ")
		s.fail(w, rq, &HTTPError{
			Status:  http.StatusMethodNotAllowed,
			Message: "The " + r.Method + " method is not supported for route " + path + ". Supported methods: " + list + ".",
			Header:  http.Header{"Allow": {list}},
		})
	}
}

// rowReadsBody reports whether dispatch hands the request to a Laravel
// row whose body step reads a multipart body.
func (s *Server) rowReadsBody(rq *Request) bool {
	r := rq.R
	if bodyKindOf(r) != multipartBody || rq.st.publicHit {
		return false
	}
	h, _ := s.mux.Handler(r)
	rh, ok := h.(*rowHandler)
	return ok && rh.route.Access != Static
}

// step is one named stage of a row's pipeline (2.2). A step that answers
// the request itself returns errAnswered.
type step struct {
	name string
	run  func(w http.ResponseWriter, rq *Request) error
}

var errAnswered = errors.New("web: answered")

// steps builds a row's pipeline in Laravel's effective order for it.
func (s *Server) steps(r *Route) []step {
	out := []step{{"clientIP", s.stepClientIP}}
	if r.Access == Static {
		return append(out, step{"handler", r.Handle})
	}
	out = append(out,
		step{"session", s.stepSession},
		step{"crossOrigin", s.stepCrossOrigin},
		step{"body", s.stepBody},
		step{"csrf", s.stepCSRF},
	)
	if r.Access >= Auth {
		out = append(out, step{"auth", s.stepAuth})
	}
	if r.Limit != "" {
		out = append(out, step{"throttle", s.stepThrottle})
	}
	out = append(out, step{"bindings", s.stepBindings})
	if r.Access == Guest {
		out = append(out, step{"guest", s.stepGuest})
	}
	if r.Access >= Auth {
		out = append(out, step{"user-active", s.stepUserActive})
	}
	if r.Access >= Member {
		out = append(out, step{"two-factor", s.stepTwoFactor})
	}
	if r.Access == Admin {
		out = append(out, step{"admin", s.stepAdmin})
	}
	if !safeMethod(r.Method) && r.Body != NoBody {
		out = append(out, step{"multipart", s.stepMultipart})
	}
	if r.Demo {
		out = append(out, step{"block-in-demo", s.stepBlockInDemo})
	}
	if !safeMethod(r.Method) && s.d.Gate != nil {
		out = append(out, step{"reset-gate", s.stepResetGate})
	}
	return append(out, step{"handler", r.Handle})
}

// rowHandler is a row's pipeline, the only kind of handler in the mux.
type rowHandler struct {
	s     *Server
	route *Route
	steps []step
}

func isRow(h http.Handler) bool {
	_, ok := h.(*rowHandler)
	return ok
}

func isPublicRow(h http.Handler) bool {
	rh, ok := h.(*rowHandler)
	return ok && rh.route.Access == Static && slices.Contains(publicFiles, rh.route.Pattern)
}

// assetsRouteMatches is Laravel's assets.show regex for a path ServeMux
// answers with its own redirect (a non-canonical path such as
// /assets/<version>/css//app.css): {version} is [^/]+ and {path} is .*,
// matched against the trimmed, decoded path (UriValidator), so Laravel
// matches these on GET and HEAD and answers 405 or the OPTIONS list on
// other methods. The asset handler's exact lookup then 404s a GET.
func assetsRouteMatches(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/assets/")
	if !ok {
		return false
	}
	version, _, ok := strings.Cut(rest, "/")
	return ok && version != ""
}

func (h *rowHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	st := stateOf(r)
	rq := st.rq
	rq.R, rq.Route = r, h.route
	s := h.s
	// Deferred first, so it runs last: after the commit that saves the
	// session.
	defer func() {
		if st.leave != nil {
			st.leave()
		}
	}()
	var cw *commitWriter
	if h.route.Access != Static {
		cw = &commitWriter{inner: w, s: s, rq: rq}
		w = cw
	}
	for _, stp := range h.steps {
		if err := stp.run(w, rq); err != nil {
			if !errors.Is(err, errAnswered) {
				s.fail(w, rq, err)
			}
			break
		}
	}
	if cw != nil && !cw.hooked {
		cw.WriteHeader(http.StatusOK)
	}
}

// stepResetGate answers a write that a demo reset overtook as the
// maintenance page does, and saves no session.
func (s *Server) stepResetGate(w http.ResponseWriter, rq *Request) error {
	leave, ok := s.d.Gate.Enter(rq.st.generation)
	if !ok {
		rq.st.noSession = true
		s.respondError(w, rq, http.StatusServiceUnavailable, "Service Unavailable", http.Header{"Retry-After": {"5"}})
		return errAnswered
	}
	rq.st.leave = leave
	return nil
}

// stepAdmin is RequireAdmin: abort(403).
func (s *Server) stepAdmin(_ http.ResponseWriter, rq *Request) error {
	if rq.User == nil || rq.User.Role != store.RoleAdmin {
		return &HTTPError{Status: http.StatusForbidden}
	}
	return nil
}

func routeLabel(rq *Request) string {
	if rq.Route == nil {
		return ""
	}
	if rq.Route.Name != "" {
		return rq.Route.Name
	}
	return rq.Route.Method + " " + rq.Route.Pattern
}
