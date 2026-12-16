package web

import (
	"errors"
	"net/http"
	"strings"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// showLogin is LoginController::showLoginForm. The one-click demo login is
// offered only once the active demo account exists.
func (s *Server) showLogin(w http.ResponseWriter, rq *Request) error {
	page := LoginPage{Page: s.page(rq, "")}
	if s.d.Demo.On() {
		email, password := s.d.Demo.LoginAccount()
		u, ok, err := store.UserByEmail(rq.R.Context(), s.d.DB.Read(), email)
		if err != nil {
			return err
		}
		if ok && !u.DeactivatedAt.Valid {
			page.DemoLoginAvailable, page.DemoEmail, page.DemoPassword = true, email, password
		}
	}
	return s.render(w, rq, http.StatusOK, "auth/login", page)
}

// loginForm is LoginRequest's validated input.
type loginForm struct {
	Email, Password string
	Remember        bool
}

// parseLogin is LoginRequest::rules.
func parseLogin(in validate.Input) (loginForm, error) {
	v := validate.New(in)
	v.Field("email", validate.Required, validate.String, validate.Email)
	v.Field("password", validate.Required, validate.String)
	v.Field("remember", validate.Sometimes)
	if v.Fails() {
		return loginForm{}, &ValidationError{Bag: "default", Errors: v.Errors(), Input: in}
	}
	email, _ := in.String("email")
	password, _ := in.String("password")
	// $this->boolean('remember'): filter_var's boolean, not PHP truthiness
	// (the login page's old('remember') checkbox uses truthiness).
	r, _ := in.Get("remember")
	return loginForm{Email: email, Password: password, Remember: validate.FilterBool(r)}, nil
}

// login is LoginController::login: LoginRequest's rules, then
// authenticate (the throttle, the timeboxed attempt), then
// redirect()->intended('/') with the remember cookie when asked for. A
// refusal goes back with its message on email, as the ValidationException
// authenticate throws.
func (s *Server) login(w http.ResponseWriter, rq *Request) error {
	f, err := parseLogin(rq.Input)
	if err != nil {
		return err
	}
	res, err := s.d.Auth.Login(rq.R.Context(), rq.Session, auth.LoginInput{
		Email: f.Email, Password: f.Password, IP: rq.ClientIP.String(), Remember: f.Remember,
	})
	var throttled *auth.ThrottledError
	switch {
	case errors.As(err, &throttled), errors.Is(err, auth.ErrFailed):
		return emailError(err.Error())
	case err != nil:
		return err
	}
	if res.Remember != "" {
		http.SetCookie(w, s.d.Sessions.NewCookie(auth.RememberCookie, res.Remember, auth.RememberMaxAge, rq.HTTPS))
	}
	return s.redirectIntended(w, rq, "/")
}

// emailError is ValidationException::withMessages(['email' => msg]).
func emailError(msg string) *ValidationError {
	return &ValidationError{Bag: "default", Errors: fieldError("email", msg)}
}

// fieldError is the one message of withErrors([key => msg]).
func fieldError(key, msg string) validate.Errors {
	var e validate.Errors
	e.Add(key, msg)
	return e
}

// flashError is back()->withErrors([key => msg]): the message in the
// default bag for the next request.
func flashError(rq *Request, key, msg string) {
	rq.Session.FlashErrors("default", fieldError(key, msg))
}

// logout is LoginController::logout: SessionGuard::logout (the remember
// token cycled unless empty, the remember cookie forgotten when the request
// sent one), the session invalidated with a new token, then /login with the
// remembered-device cookie forgotten.
func (s *Server) logout(w http.ResponseWriter, rq *Request) error {
	if err := s.d.Auth.Logout(rq.R.Context(), rq.Session, rq.User); err != nil {
		return err
	}
	rq.User = nil
	s.forgetAuthCookies(w, rq)
	return s.redirect(w, rq, "/login")
}

// forgetAuthCookies forgets two_factor_remember, and klog_remember when the
// request sent one (SessionGuard::clearUserDataFromStorage forgets the
// recaller only then). Like clearUserDataFromStorage it first unqueues any
// klog_remember this request set (the remember step's re-issue under the
// current secret), so the response never carries both. A value that is not
// shaped like a cookie the app issues is left alone: PHP's EncryptCookies
// turns a value that does not decrypt into null, so the guard sees no
// recaller and forgets nothing.
func (s *Server) forgetAuthCookies(w http.ResponseWriter, rq *Request) {
	unqueueCookie(w.Header(), auth.RememberCookie)
	if c, err := rq.R.Cookie(auth.RememberCookie); err == nil {
		if _, _, ok := s.d.Auth.ParseRemember(c.Value); ok {
			http.SetCookie(w, s.d.Sessions.ForgetCookie(auth.RememberCookie, rq.HTTPS))
		}
	}
	http.SetCookie(w, s.d.Sessions.ForgetCookie(auth.DeviceCookie, rq.HTTPS))
}

// unqueueCookie is CookieJar::unqueue: it drops the Set-Cookie lines for
// name set so far.
func unqueueCookie(h http.Header, name string) {
	prefix := name + "="
	lines := h["Set-Cookie"]
	kept := lines[:0]
	for _, l := range lines {
		if !strings.HasPrefix(l, prefix) {
			kept = append(kept, l)
		}
	}
	if len(kept) == 0 {
		h.Del("Set-Cookie")
		return
	}
	h["Set-Cookie"] = kept
}

// demoLogin is DemoLoginController::store: 404 outside demo mode, 503 when
// the active demo account does not exist, otherwise a login as it (no
// remember cookie) and redirect()->intended('/'). Laravel's 503 page does
// not print the abort message; JSON carries it.
func (s *Server) demoLogin(w http.ResponseWriter, rq *Request) error {
	if !s.d.Demo.On() {
		return &HTTPError{Status: http.StatusNotFound}
	}
	email, _ := s.d.Demo.LoginAccount()
	_, err := s.d.Auth.DemoLogin(rq.R.Context(), rq.Session, email)
	if errors.Is(err, auth.ErrDemoUnavailable) {
		// An HttpException: answered, never reported to the error log.
		s.respondError(w, rq, http.StatusServiceUnavailable, err.Error(), nil)
		return errAnswered
	}
	if err != nil {
		return err
	}
	return s.redirectIntended(w, rq, "/")
}
