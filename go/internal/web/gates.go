package web

import (
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"

	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/store"
)

// stepSession is StartSession and ShareErrorsFromSession: load or start the
// session and resolve its user. A user row that is gone is a guest. A
// remember cookie is not looked at here (resolveRemember).
func (s *Server) stepSession(_ http.ResponseWriter, rq *Request) error {
	sess, err := s.d.Sessions.Load(rq.R.Context(), rq.R)
	if err != nil {
		return err
	}
	rq.Session = sess
	if sess.UserID != 0 {
		u, ok, err := store.UserByID(rq.R.Context(), s.d.DB.Read(), sess.UserID)
		if err != nil {
			return err
		}
		if ok {
			rq.User = &u
		}
	}
	return nil
}

// stepGuest is RedirectIfAuthenticated: a signed-in user goes to "/".
func (s *Server) stepGuest(w http.ResponseWriter, rq *Request) error {
	if err := s.resolveRemember(w, rq); err != nil {
		return err
	}
	if rq.User == nil {
		return nil
	}
	if err := s.redirect(w, rq, "/"); err != nil {
		return err
	}
	return errAnswered
}

// stepAuth is Authenticate with Handler::unauthenticated: JSON gets 401;
// otherwise Redirector::guest stores the intended URL (the full URL of a
// GET, else the previous URL) and redirects to the login page.
func (s *Server) stepAuth(w http.ResponseWriter, rq *Request) error {
	if err := s.resolveRemember(w, rq); err != nil {
		return err
	}
	if rq.User != nil {
		return nil
	}
	if rq.JSON() {
		s.writeJSON(w, http.StatusUnauthorized, []byte(`{"message":"Unauthenticated."}`))
		return errAnswered
	}
	if rq.R.Method == http.MethodGet {
		rq.Session.SetIntendedURL(currentURL(rq))
	} else {
		rq.Session.SetIntendedURL(s.previous(rq))
	}
	if err := s.redirect(w, rq, "/login"); err != nil {
		return err
	}
	return errAnswered
}

// stepThrottle is ThrottleRequests (section 11). An unnamed throttle:N,1 is
// keyed by sha1 of the user id, or of "|" and the IP for a guest; the demo
// limiters are keyed by md5 of their name and the IP, and exist only in
// demo mode (Limit::none() otherwise, which sends no headers).
func (s *Server) stepThrottle(w http.ResponseWriter, rq *Request) error {
	// The key is the user's id when there is one, so a remember cookie is
	// resolved first, as Laravel's $request->user() does.
	if err := s.resolveRemember(w, rq); err != nil {
		return err
	}
	key, maxAttempts, apply, err := s.throttleKey(rq)
	if err != nil || !apply {
		return err
	}
	var d store.Decision
	err = s.d.DB.Write(rq.R.Context(), func(tx *store.Tx) error {
		var err error
		d, err = store.Attempt(tx.Context(), tx, key, maxAttempts, time.Minute, rq.Now)
		return err
	})
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("X-RateLimit-Limit", strconv.Itoa(maxAttempts))
	h.Set("X-RateLimit-Remaining", strconv.Itoa(d.Remaining))
	if d.Allowed {
		return nil
	}
	retry := int64(d.RetryAfter / time.Second)
	return &HTTPError{Status: http.StatusTooManyRequests, Message: "Too Many Attempts.", Header: http.Header{
		"Retry-After":       {strconv.FormatInt(retry, 10)},
		"X-Ratelimit-Reset": {strconv.FormatInt(rq.Now.Unix()+retry, 10)},
	}}
}

// throttleKey is the limiter key and limit of the row's throttle, and
// whether it applies at all.
func (s *Server) throttleKey(rq *Request) (key string, maxAttempts int, apply bool, err error) {
	switch name := rq.Route.Limit; name {
	case LimitDemoWrites, LimitDemoChunks:
		if !s.d.Demo.On() {
			return "", 0, false, nil
		}
		maxAttempts = demo.WritesPerMinute
		if name == LimitDemoChunks {
			maxAttempts = demo.ChunksPerMinute
		}
		sum := md5.Sum([]byte(name + rq.ClientIP.String()))
		return hex.EncodeToString(sum[:]), maxAttempts, true, nil
	default:
		n, err := strconv.Atoi(name)
		if err != nil {
			return "", 0, false, err
		}
		signature := "|" + rq.ClientIP.String()
		if rq.User != nil {
			signature = strconv.FormatInt(rq.User.ID, 10)
		}
		sum := sha1.Sum([]byte(signature))
		return hex.EncodeToString(sum[:]), n, true, nil
	}
}

// bindings resolve the route wildcards SubstituteBindings loads.
var bindings = map[string]func(rq *Request, s *Server, key string) (bool, error){
	"memory": func(rq *Request, s *Server, key string) (bool, error) {
		m, ok, err := store.MemoryByRouteKey(rq.R.Context(), s.d.DB.Read(), key)
		if ok {
			rq.Memory = &m
		}
		return ok, err
	},
	"user": func(rq *Request, s *Server, key string) (bool, error) {
		u, ok, err := store.UserByRouteKey(rq.R.Context(), s.d.DB.Read(), key)
		if ok {
			rq.Target = &u
		}
		return ok, err
	},
	"uploadSession": func(rq *Request, s *Server, key string) (bool, error) {
		u, ok, err := store.UploadSessionByRouteKey(rq.R.Context(), s.d.DB.Read(), key)
		if ok {
			rq.Upload = &u
		}
		return ok, err
	},
}

// stepBindings is SubstituteBindings: a missing (or soft-deleted) model is
// a 404 with Laravel's model message.
func (s *Server) stepBindings(_ http.ResponseWriter, rq *Request) error {
	for _, name := range rq.Route.Bind {
		key := rq.PathValue(name)
		ok, err := bindings[name](rq, s, key)
		if err != nil {
			return err
		}
		if !ok {
			return modelNotFound(name, key)
		}
	}
	return nil
}

// stepBlockInDemo is BlockInDemo: in demo mode, back with the flash error.
func (s *Server) stepBlockInDemo(w http.ResponseWriter, rq *Request) error {
	if !s.d.Demo.On() {
		return nil
	}
	if err := rq.Session.Flash("error", demo.BlockedMessage); err != nil {
		return err
	}
	if err := s.back(w, rq); err != nil {
		return err
	}
	return errAnswered
}
