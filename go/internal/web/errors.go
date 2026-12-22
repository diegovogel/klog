package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web/static"
)

// HTTPError is an HttpException: the status, the exception message (what
// the JSON body and the 403 page print) and extra headers.
type HTTPError struct {
	Status  int
	Message string
	Header  http.Header
}

func (e *HTTPError) Error() string { return fmt.Sprintf("http %d: %s", e.Status, e.Message) }

// ValidationError is a failed form: back with the errors and the request's
// input as old input (without password fields), or 422 JSON when the
// request expects JSON.
type ValidationError struct {
	Bag    string
	Errors validate.Errors
}

func (e *ValidationError) Error() string { return "validation failed: " + validate.Summary(e.Errors) }

// modelClasses are the Eloquent classes behind the route bindings, as
// ModelNotFoundException names them.
var modelClasses = map[string]string{
	"memory":        `App\Models\Memory`,
	"user":          `App\Models\User`,
	"uploadSession": `App\Models\UploadSession`,
	"media":         `App\Models\Media`,
}

// modelNotFound is the 404 of a binding miss: "No query results for model
// [App\Models\Memory] 999" (ModelNotFoundException::setModel).
func modelNotFound(binding, key string) *HTTPError {
	return &HTTPError{Status: http.StatusNotFound, Message: "No query results for model [" + modelClasses[binding] + "] " + key}
}

// modelNotFoundNoKey is the 404 of a firstOrFail on a query: "No query
// results for model [App\Models\UploadSession]." (no ids, so a period
// ends it).
func modelNotFoundNoKey(binding string) *HTTPError {
	return &HTTPError{Status: http.StatusNotFound, Message: "No query results for model [" + modelClasses[binding] + "]."}
}

// dontFlash is the Handler's $dontFlash: never flashed as old input.
var dontFlash = []string{"current_password", "password", "password_confirmation"}

// fail is the only mapping from an error to a response (2.8).
func (s *Server) fail(w http.ResponseWriter, rq *Request, err error) {
	var he *HTTPError
	var ve *ValidationError
	switch {
	case errors.Is(err, errTooLarge):
		s.tooLarge(w, rq, msgPostTooLarge)
	case errors.Is(err, errKeysTooLarge):
		s.tooLarge(w, rq, "The cumulative size of the input keys is too large.")
	case errors.Is(err, errJSONTooLarge):
		// PHP runs out of memory in TrimStrings, before SecurityHeaders and
		// StartSession, as for the 413s below.
		s.logError(rq, err)
		clear(w.Header())
		rq.st.noSession = true
		s.respondError(w, rq, http.StatusInternalServerError, "Server Error", nil)
	case errors.As(err, &he):
		// An answer the app chose; PHP does not report an HttpException.
		s.respondError(w, rq, he.Status, he.Message, he.Header)
	case errors.As(err, &ve):
		s.failValidation(w, rq, ve)
	default:
		s.logError(rq, err)
		s.respondError(w, rq, http.StatusInternalServerError, "Server Error", nil)
	}
}

const msgPostTooLarge = "The POST data is too large."

// tooLarge is the 413 of ValidatePostSize or TrimStrings, global middleware
// that answers before SecurityHeaders and StartSession run in PHP, wherever
// Go finds the overflow: no header set so far is kept (security headers, a
// throttle's X-RateLimit-*), and the session is not saved, so no cookie.
func (s *Server) tooLarge(w http.ResponseWriter, rq *Request, msg string) {
	clear(w.Header())
	rq.st.noSession = true
	s.respondError(w, rq, http.StatusRequestEntityTooLarge, msg, nil)
}

func (s *Server) logError(rq *Request, err error) {
	attrs := []slog.Attr{slog.String("route", routeLabel(rq)), slog.Any("err", err)}
	// What an error keeps out of its text, so that one cause is one mail.
	var detailed interface{ LogAttrs() []slog.Attr }
	if errors.As(err, &detailed) {
		attrs = append(attrs, detailed.LogAttrs()...)
	}
	s.d.Logger.LogAttrs(rq.R.Context(), s.errorLevel(rq, err), err.Error(), attrs...)
}

// errorLevel is error, which is mailed, except for a failure the client
// caused by leaving, or the shutdown by cutting the request: PHP does not
// notice either. A failure that only happens at the same time stays an
// error.
func (s *Server) errorLevel(rq *Request, err error) slog.Level {
	gone := errors.Is(err, rq.st.log.writeErr) ||
		rq.R.Context().Err() != nil && (errors.Is(err, context.Canceled) || s.d.DB.IsInterrupted(err))
	if gone {
		return slog.LevelWarn
	}
	return slog.LevelError
}

// failValidation is Handler::invalid and invalidJson.
func (s *Server) failValidation(w http.ResponseWriter, rq *Request, ve *ValidationError) {
	if rq.JSON() {
		_ = s.json(w, http.StatusUnprocessableEntity, jsonObject{{"message", validate.Summary(ve.Errors)}, {"errors", ve.Errors}})
		return
	}
	bag := ve.Bag
	if bag == "" {
		bag = "default"
	}
	// $request->input('_error_bag', $exception->errorBag)
	if v, ok := rq.Input.Get("_error_bag"); ok && v.Kind == validate.KindString {
		bag = v.Str
	}
	in := rq.Input.Except(dontFlash...)
	rq.Session.FlashInput(in.WithoutFiles())
	rq.Session.FlashErrors(bag, ve.Errors)
	_ = s.back(w, rq)
}

func writeErrorsJSON(b *bytes.Buffer, e validate.Errors) {
	keys := e.Keys()
	if len(keys) == 0 {
		b.WriteString("[]")
		return
	}
	b.WriteString("{")
	for i, k := range keys {
		if i > 0 {
			b.WriteString(",")
		}
		writePHPString(b, k, true)
		b.WriteString(":[")
		for j, m := range e.Get(k) {
			if j > 0 {
				b.WriteString(",")
			}
			writePHPString(b, m, true)
		}
		b.WriteString("]")
	}
	b.WriteString("}")
}

// symfonyStatusText is Response::$statusTexts for the statuses that get
// Symfony's fallback page (no Laravel view).
var symfonyStatusText = map[int]string{
	400: "Bad Request", 405: "Method Not Allowed", 409: "Conflict", 413: "Content Too Large",
	415: "Unsupported Media Type", 416: "Range Not Satisfiable", 422: "Unprocessable Content",
	501: "Not Implemented", 502: "Bad Gateway", 504: "Gateway Timeout",
}

// respondError renders an HttpException as Laravel's Handler does with
// debug off: the error page, or {"message": ...} pretty-printed with
// unescaped slashes and Unicode (prepareJsonResponse).
func (s *Server) respondError(w http.ResponseWriter, rq *Request, status int, message string, header http.Header) {
	h := w.Header()
	for k, v := range header {
		h[k] = v
	}
	h.Set("Cache-Control", "no-cache, private")
	if ExpectsJSON(rq.R) {
		var b bytes.Buffer
		b.WriteString("{\n    \"message\": ")
		writePHPString(&b, message, false)
		b.WriteString("\n}")
		s.writeJSON(w, status, b.Bytes())
		return
	}
	page := "errors/" + strconv.Itoa(status)
	data := ErrorPage{Code: status, Message: message}
	if !s.views.Has(page) {
		page = "errors/fallback"
		data.Title = symfonyStatusText[status]
		if data.Title == "" {
			data.Title = http.StatusText(status)
		}
	}
	body, err := s.views.Bytes(page, data)
	if err != nil {
		s.logError(rq, err)
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("Server Error"))
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-cache, private")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writePHPString is json_encode of a string (static.AppendJSONString).
func writePHPString(b *bytes.Buffer, s string, escape bool) {
	b.Write(static.AppendJSONString(b.AvailableBuffer(), s, escape))
}
