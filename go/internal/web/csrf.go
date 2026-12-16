package web

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/validate"
)

// errCSRF is ValidateCsrfToken's TokenMismatchException, which Laravel
// renders as a 419.
var errCSRF = &HTTPError{Status: 419, Message: "CSRF token mismatch."}

// newCrossOrigin is the header check of section 6 (D33), with KLOG_URL's
// origin trusted as PHP's check builds it: lower(scheme)://lower(host[:port]).
func newCrossOrigin(c *config.Config) (*http.CrossOriginProtection, error) {
	cop := http.NewCrossOriginProtection()
	origin := strings.ToLower(c.URL.Scheme) + "://" + strings.ToLower(c.URL.Host)
	if err := cop.AddTrustedOrigin(origin); err != nil {
		return nil, fmt.Errorf("web: KLOG_URL as a trusted origin: %w", err)
	}
	return cop, nil
}

// stepCrossOrigin runs before any multipart part is read: unsafe methods
// only, from the headers alone.
func (s *Server) stepCrossOrigin(_ http.ResponseWriter, rq *Request) error {
	if err := s.cop.Check(rq.R); err != nil {
		return errCSRF
	}
	return nil
}

// stepCSRF is VerifyCsrfToken::tokensMatch for unsafe methods: the input's
// _token when it is truthy (the body's, else the query string's), else
// X-CSRF-TOKEN, compared in constant time. There is no X-XSRF-TOKEN (D33).
// PHP decides on the last _token text part of a multipart body, so a
// token that fails while parts remain is not the answer yet: the head
// reads on to the next _token part (2.5 step 2). Files already spooled are
// removed before the 419.
func (s *Server) stepCSRF(_ http.ResponseWriter, rq *Request) error {
	if safeMethod(rq.R.Method) {
		return nil
	}
	for !s.tokenMatches(rq) {
		mp := rq.st.mp
		if mp == nil || mp.done && mp.pending == nil {
			s.removeSpool(rq.st)
			return errCSRF
		}
		mp.tokenSeen = false
		if err := s.readParts(rq, true); err != nil {
			return err
		}
		rq.Input = mp.input()
	}
	return nil
}

// tokenMatches is tokensMatch on the input without files: Laravel's
// input('_token') never reads a file part named _token.
func (s *Server) tokenMatches(rq *Request) bool {
	in := rq.Input
	if mp := rq.st.mp; mp != nil {
		in = mp.textInput()
	}
	var token string
	isString := false
	if v, ok := in.Get("_token"); ok && phpTruthy(v) {
		token, isString = v.Str, v.Kind == validate.KindString
	} else if h := rq.R.Header.Get("X-CSRF-TOKEN"); h != "" {
		token, isString = h, true
	}
	want := rq.Session.Token()
	return isString && want != "" && subtle.ConstantTimeCompare([]byte(token), []byte(want)) == 1
}

// phpTruthy is PHP's boolean conversion of an input value.
func phpTruthy(v validate.Value) bool {
	switch v.Kind {
	case validate.KindString:
		return v.Str != "" && v.Str != "0"
	case validate.KindBool:
		return v.Bool
	case validate.KindNumber:
		f, err := strconv.ParseFloat(v.Str, 64)
		return err != nil || f != 0
	case validate.KindMap:
		return v.Map != nil && v.Map.Len() > 0
	case validate.KindFile:
		return true
	}
	return false
}
