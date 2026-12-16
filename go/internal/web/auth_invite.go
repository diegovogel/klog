package web

import (
	"errors"
	"net/http"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/validate"
)

// showInvite is InviteController::show: the accept form for a usable
// invite, else a 404.
func (s *Server) showInvite(w http.ResponseWriter, rq *Request) error {
	token := rq.PathValue("token")
	_, u, ok, err := s.d.Auth.InviteByToken(rq.R.Context(), token)
	if err != nil {
		return err
	}
	if !ok {
		return &HTTPError{Status: http.StatusNotFound}
	}
	return s.render(w, rq, http.StatusOK, "auth/accept-invite",
		AcceptInvitePage{Page: s.page(rq, ""), Token: token, Email: u.Email, Name: u.Name})
}

// acceptForm is AcceptInviteRequest's validated input.
type acceptForm struct{ Name, Password string }

// parseAcceptInvite is AcceptInviteRequest::rules. It runs before the token
// is looked at, as a FormRequest resolves before the controller method, so
// an invalid body goes back with its errors even for a dead token.
func parseAcceptInvite(in validate.Input) (acceptForm, error) {
	v := validate.New(in)
	v.Field("name", validate.Required, validate.String, validate.Max(255))
	v.Field("password", validate.Required, validate.Confirmed, validate.Password(8))
	if v.Fails() {
		return acceptForm{}, &ValidationError{Bag: "default", Errors: v.Errors(), Input: in}
	}
	name, _ := in.String("name")
	password, _ := in.String("password")
	return acceptForm{Name: name, Password: password}, nil
}

// acceptInvite is InviteController::accept: validate, find the usable
// invite (404 otherwise), set the name and password, sign the user in (no
// remember cookie) and go home with the welcome flash.
func (s *Server) acceptInvite(w http.ResponseWriter, rq *Request) error {
	form, err := parseAcceptInvite(rq.Input)
	if err != nil {
		return err
	}
	ctx := rq.R.Context()
	inv, _, ok, err := s.d.Auth.InviteByToken(ctx, rq.PathValue("token"))
	if err != nil {
		return err
	}
	if !ok {
		return &HTTPError{Status: http.StatusNotFound}
	}
	u, err := s.d.Auth.AcceptInvite(ctx, rq.Session, inv, form.Name, form.Password)
	if errors.Is(err, auth.ErrInviteConsumed) {
		return &HTTPError{Status: http.StatusNotFound}
	}
	if err != nil {
		return err
	}
	rq.User = &u
	if err := rq.Session.Flash("success", "Welcome to "+s.d.Config.AppName+"."); err != nil {
		return err
	}
	return s.redirect(w, rq, "/")
}
