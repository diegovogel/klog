package web

import (
	"context"
	"errors"
	"net/http"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// The account section's actions (AccountSettingsController).

// currentPassword is the current_password rule for u.
func (s *Server) currentPassword(ctx context.Context, u store.User) validate.Rule {
	return validate.CurrentPassword(func(v validate.Value) bool {
		return v.Kind == validate.KindString && s.d.Auth.CheckPassword(ctx, u, v.Str)
	})
}

// accountForm is UpdateAccountRequest's validated input.
type accountForm struct{ Name, Email string }

// parseAccount is UpdateAccountRequest::rules. taken is the unique rule's
// lookup and current the current_password rule. The password is asked for
// whenever the email is not exactly the user's, and only then is it looked
// up: saving it unchanged is never refused.
func parseAccount(in validate.Input, email string, taken func(string) bool, current validate.Rule) (accountForm, error) {
	given, _ := in.Get("email")
	v := validate.New(in)
	v.Field("name", validate.Required, validate.String, validate.Max(255))
	v.Field("email", validate.Required, validate.Email, validate.Max(255),
		validate.Unique(func(val validate.Value) bool { return val.Str == email || !taken(val.Str) }))
	v.Field("current_password", validate.Bail,
		validate.RequiredIf(given.Kind != validate.KindString || given.Str != email),
		validate.Nullable, validate.String, current)
	v.Messages(map[string]string{
		"current_password.required":         "Your current password is required to change your email address.",
		"current_password.current_password": "That is not your current password.",
	})
	if v.Fails() {
		return accountForm{}, &ValidationError{Bag: "account", Errors: v.Errors()}
	}
	name, _ := in.String("name")
	return accountForm{Name: name, Email: given.Str}, nil
}

// withEmailLookup runs a form's rules with the unique rule's lookup of
// users.email, exceptID's own row aside. A lookup that failed is the answer,
// whatever the rules said.
func withEmailLookup[T any](ctx context.Context, db *store.DB, exceptID int64, parse func(taken func(string) bool) (T, error)) (T, error) {
	var lookupErr error
	v, err := parse(func(email string) bool {
		var found bool
		found, lookupErr = store.EmailTaken(ctx, db.Read(), email, exceptID)
		return found
	})
	if lookupErr != nil {
		var none T
		return none, lookupErr
	}
	return v, err
}

// updateAccount is AccountSettingsController::update.
func (s *Server) updateAccount(w http.ResponseWriter, rq *Request) error {
	ctx, u := rq.R.Context(), *rq.User
	f, err := withEmailLookup(ctx, s.d.DB, u.ID, func(taken func(string) bool) (accountForm, error) {
		return parseAccount(rq.Input, u.Email, taken, s.currentPassword(ctx, u))
	})
	if err != nil {
		return err
	}
	switch err := s.d.Auth.UpdateProfile(ctx, u, f.Name, f.Email); {
	case errors.Is(err, auth.ErrEmailTaken):
		return emailTaken("account")
	case err != nil:
		return err
	}
	return s.settingsDone(w, rq, "Account updated.")
}

// passwordForm is UpdatePasswordRequest's validated input.
type passwordForm struct{ Password string }

// parsePassword is UpdatePasswordRequest::rules.
func parsePassword(in validate.Input, current validate.Rule) (passwordForm, error) {
	v := validate.New(in)
	v.Field("current_password", validate.Bail, validate.Required, validate.String, current)
	v.Field("password", validate.Required, validate.Confirmed, validate.Password(8))
	v.Messages(map[string]string{"current_password.current_password": "That is not your current password."})
	if v.Fails() {
		return passwordForm{}, &ValidationError{Bag: "password", Errors: v.Errors()}
	}
	password, _ := in.String("password")
	return passwordForm{Password: password}, nil
}

// updatePassword is AccountSettingsController::updatePassword. The remembered
// device cookie is forgotten; the remember cookie is left, and its token is
// no longer the user's.
func (s *Server) updatePassword(w http.ResponseWriter, rq *Request) error {
	ctx, u := rq.R.Context(), *rq.User
	f, err := parsePassword(rq.Input, s.currentPassword(ctx, u))
	if err != nil {
		return err
	}
	if err := s.d.Auth.ChangePassword(ctx, rq.Session, u, f.Password); err != nil {
		return s.renewError(w, rq, err, "/settings")
	}
	http.SetCookie(w, s.d.Sessions.ForgetCookie(auth.DeviceCookie, rq.HTTPS))
	return s.settingsDone(w, rq, "Password updated.")
}

// parsePasswordOnly is the one rule of a form that only asks for the
// password again. A custom message replaces the framework's for a wrong one.
func parsePasswordOnly(in validate.Input, bag, wrong string, current validate.Rule) (string, error) {
	v := validate.New(in)
	v.Field("password", validate.Bail, validate.Required, validate.String, current)
	if wrong != "" {
		v.Messages(map[string]string{"password.current_password": wrong})
	}
	if v.Fails() {
		return "", &ValidationError{Bag: bag, Errors: v.Errors()}
	}
	password, _ := in.String("password")
	return password, nil
}

// logOutOtherDevices is AccountSettingsController::logOutOtherDevices. The
// password's new hash voids every remember cookie, so this device's is issued
// again when the request sent one (SessionGuard::logoutOtherDevices).
func (s *Server) logOutOtherDevices(w http.ResponseWriter, rq *Request) error {
	ctx, u := rq.R.Context(), *rq.User
	password, err := parsePasswordOnly(rq.Input, "logout_others", "That is not your current password.", s.currentPassword(ctx, u))
	if err != nil {
		return err
	}
	device := ""
	if c, err := rq.R.Cookie(auth.DeviceCookie); err == nil {
		device = c.Value
	}
	row, err := s.d.Auth.LogOutOtherDevices(ctx, rq.Session, u, password, device)
	if err != nil {
		return s.renewError(w, rq, err, "/settings")
	}
	if c, err := rq.R.Cookie(auth.RememberCookie); err == nil {
		if _, _, ok := s.d.Auth.ParseRemember(c.Value); ok {
			unqueueCookie(w.Header(), auth.RememberCookie)
			http.SetCookie(w, s.d.Sessions.NewCookie(auth.RememberCookie, s.d.Auth.RememberValue(row), auth.RememberMaxAge, rq.HTTPS))
		}
	}
	return s.settingsDone(w, rq, "Other devices have been logged out.")
}
