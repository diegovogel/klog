package web

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"unicode/utf8"

	"github.com/diegovogel/klog/internal/validate"
)

// HTTPError is an HttpException: the status, the exception message (what
// the JSON body and the 403 page print) and extra headers.
type HTTPError struct {
	Status  int
	Message string
	Header  http.Header
}

func (e *HTTPError) Error() string { return fmt.Sprintf("http %d: %s", e.Status, e.Message) }

// ErrNotPorted is what the handlers of later phases answer: a 500.
var ErrNotPorted = errors.New("web: this route is ported in a later phase")

// ValidationError is a failed form: back with the errors and the old input
// (without password fields), or 422 JSON when the request expects JSON.
type ValidationError struct {
	Bag    string
	Errors validate.Errors
	Input  validate.Input
}

func (e *ValidationError) Error() string { return "validation failed: " + validate.Summary(e.Errors) }

// modelClasses are the Eloquent classes behind the route bindings, as
// ModelNotFoundException names them.
var modelClasses = map[string]string{
	"memory":        `App\Models\Memory`,
	"user":          `App\Models\User`,
	"uploadSession": `App\Models\UploadSession`,
}

// modelNotFound is the 404 of a binding miss: "No query results for model
// [App\Models\Memory] 999" (ModelNotFoundException::setModel).
func modelNotFound(binding, key string) *HTTPError {
	return &HTTPError{Status: http.StatusNotFound, Message: "No query results for model [" + modelClasses[binding] + "] " + key}
}

// dontFlash is the Handler's $dontFlash: never flashed as old input.
var dontFlash = []string{"current_password", "password", "password_confirmation"}

// fail is the only mapping from an error to a response (2.8).
func (s *Server) fail(w http.ResponseWriter, rq *Request, err error) {
	var he *HTTPError
	var ve *ValidationError
	switch {
	case errors.Is(err, errTooLarge), errors.Is(err, errKeysTooLarge):
		// ValidatePostSize's and TrimStrings' answers, before SecurityHeaders
		// and the session in PHP: no security headers, no session cookie.
		removeSecurityHeaders(w.Header())
		if cw, ok := w.(*commitWriter); ok && !cw.hooked {
			cw.rq.Session = nil
		}
		msg := "The POST data is too large."
		if errors.Is(err, errKeysTooLarge) {
			msg = "The cumulative size of the input keys is too large."
		}
		s.respondError(w, rq, http.StatusRequestEntityTooLarge, msg, nil)
	case errors.As(err, &he):
		if he.Status >= 500 {
			s.logError(rq, err)
		}
		s.respondError(w, rq, he.Status, he.Message, he.Header)
	case errors.As(err, &ve):
		s.failValidation(w, rq, ve)
	default:
		s.logError(rq, err)
		s.respondError(w, rq, http.StatusInternalServerError, "Server Error", nil)
	}
}

func (s *Server) logError(rq *Request, err error) {
	s.d.Logger.LogAttrs(rq.R.Context(), slog.LevelError, err.Error(),
		slog.String("route", routeLabel(rq)), slog.Any("err", err))
}

// failValidation is Handler::invalid and invalidJson.
func (s *Server) failValidation(w http.ResponseWriter, rq *Request, ve *ValidationError) {
	if rq.JSON() {
		var b bytes.Buffer
		b.WriteString(`{"message":`)
		writePHPString(&b, validate.Summary(ve.Errors), true)
		b.WriteString(`,"errors":`)
		writeErrorsJSON(&b, ve.Errors)
		b.WriteString("}")
		s.writeJSON(w, http.StatusUnprocessableEntity, b.Bytes())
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
	in := ve.Input
	if in.Len() == 0 {
		in = rq.Input
	}
	in = in.Except(dontFlash...)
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

// writePHPString is json_encode of a string. escape is the default flags
// (slashes escaped, non-ASCII as \uXXXX); without it, JSON_UNESCAPED_SLASHES
// and JSON_UNESCAPED_UNICODE, which still escape U+2028 and U+2029.
// Invalid UTF-8 is replaced, where PHP would fail the whole encoding.
func writePHPString(b *bytes.Buffer, s string, escape bool) {
	const hexDigits = "0123456789abcdef"
	u4 := func(r rune) {
		b.WriteString(`\u`)
		for shift := 12; shift >= 0; shift -= 4 {
			b.WriteByte(hexDigits[(r>>shift)&15])
		}
	}
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '/':
			if escape {
				b.WriteString(`\/`)
			} else {
				b.WriteByte('/')
			}
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			u4(r)
		case r < utf8.RuneSelf:
			b.WriteRune(r)
		case r == 0x2028 || r == 0x2029:
			u4(r)
		case !escape:
			b.WriteRune(r)
		case r > 0xFFFF:
			r -= 0x10000
			u4(0xD800 + r>>10)
			u4(0xDC00 + r&0x3FF)
		default:
			u4(r)
		}
	}
	b.WriteByte('"')
}
