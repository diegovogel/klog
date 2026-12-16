package web

import (
	"net/http"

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

// login is LoginController::login. Authentication is phase 4.
func (s *Server) login(_ http.ResponseWriter, rq *Request) error {
	if _, err := parseLogin(rq.Input); err != nil {
		return err
	}
	return ErrNotPorted
}

// logout is LoginController::logout. Phase 4 (S6) ports it.
func (s *Server) logout(http.ResponseWriter, *Request) error { return ErrNotPorted }

// demoLogin is DemoLoginController::store. Phase 4 (S6) ports it.
func (s *Server) demoLogin(http.ResponseWriter, *Request) error { return ErrNotPorted }
