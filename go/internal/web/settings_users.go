package web

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// The users section's actions (UserManagementController). A refusal and a
// failure both come back to the settings page under one key of the default
// bag. A failure is logged and shows a fixed text, never its own message.

const (
	inviteFailed     = "Could not send the invitation. Check the mail configuration and try again."
	roleFailed       = "Could not change the role. Try again."
	deactivateFailed = "Could not deactivate the user. Try again."
)

// settingsRefused is redirect()->route('settings')->withErrors([key => msg]).
func (s *Server) settingsRefused(w http.ResponseWriter, rq *Request, key, msg string) error {
	flashError(rq, key, msg)
	return s.redirect(w, rq, "/settings")
}

// actionFailed is report($e) with the fixed text in place of the error's.
func (s *Server) actionFailed(w http.ResponseWriter, rq *Request, key, msg, what string, err error) error {
	s.d.Logger.LogAttrs(rq.R.Context(), s.errorLevel(rq, err), what, slog.String("route", routeLabel(rq)), slog.Any("err", err))
	return s.settingsRefused(w, rq, key, msg)
}

// inviteURL is the setup link an invite mail carries, on KLOG_URL and never
// the request's Host (D50).
func (s *Server) inviteURL(token string) string {
	return s.d.Config.URL.String() + "/invites/" + token
}

// parseInvite is InviteUserRequest. taken is the unique rule's lookup.
func parseInvite(in validate.Input, taken func(string) bool) (auth.NewInvite, error) {
	v := validate.New(in)
	v.Field("name", validate.Required, validate.String, validate.Max(255))
	v.Field("email", validate.Required, validate.Email, validate.Max(255),
		validate.Unique(func(val validate.Value) bool { return !taken(val.Str) }))
	v.Field("role", validate.Required, validate.In(string(store.RoleAdmin), string(store.RoleMember)))
	if v.Fails() {
		return auth.NewInvite{}, &ValidationError{Bag: "invite", Errors: v.Errors()}
	}
	name, _ := in.String("name")
	email, _ := in.String("email")
	role, _ := in.String("role")
	return auth.NewInvite{Name: name, Email: email, Role: store.UserRole(role)}, nil
}

// emailTaken is the unique rule's answer, as when the rule itself finds the
// user: the write found the address in use.
func emailTaken(bag string) error {
	var taken validate.Errors
	taken.Add("email", validate.Message("unique", "email", nil))
	return &ValidationError{Bag: bag, Errors: taken}
}

// inviteUser is UserManagementController::invite.
func (s *Server) inviteUser(w http.ResponseWriter, rq *Request) error {
	ctx := rq.R.Context()
	invite, err := withEmailLookup(ctx, s.d.DB, 0, func(taken func(string) bool) (auth.NewInvite, error) {
		return parseInvite(rq.Input, taken)
	})
	if err != nil {
		return err
	}
	// A browser that goes away must not leave the invite half made.
	send, done := s.outliveClient(ctx)
	defer done()
	_, err = s.d.Auth.Invite(send, invite, s.inviteURL)
	switch {
	case errors.Is(err, auth.ErrEmailTaken):
		return emailTaken("invite")
	case err != nil:
		return s.actionFailed(w, rq, "invite", inviteFailed, "Sending an invitation failed", err)
	}
	return s.settingsDone(w, rq, "Invitation sent.")
}

// resendInvite is UserManagementController::resendInvite.
func (s *Server) resendInvite(w http.ResponseWriter, rq *Request) error {
	send, done := s.outliveClient(rq.R.Context())
	defer done()
	_, err := s.d.Auth.ResendInvite(send, rq.Target.ID, s.inviteURL)
	var refused *auth.RefusedError
	switch {
	case errors.As(err, &refused):
		return s.settingsRefused(w, rq, "invite", refused.Message)
	case err != nil:
		return s.actionFailed(w, rq, "invite", inviteFailed, "Resending an invitation failed", err)
	}
	return s.settingsDone(w, rq, "Invitation resent.")
}

// parseRole is UpdateUserRoleRequest.
func parseRole(in validate.Input) (store.UserRole, error) {
	v := validate.New(in)
	v.Field("role", validate.Required, validate.In(string(store.RoleAdmin), string(store.RoleMember)))
	if v.Fails() {
		return "", &ValidationError{Errors: v.Errors()}
	}
	role, _ := in.String("role")
	return store.UserRole(role), nil
}

// updateUserRole is UserManagementController::updateRole.
func (s *Server) updateUserRole(w http.ResponseWriter, rq *Request) error {
	role, err := parseRole(rq.Input)
	if err != nil {
		return err
	}
	if rq.Target.ID == rq.User.ID && role != store.RoleAdmin {
		return s.settingsRefused(w, rq, "role", "You cannot demote yourself.")
	}
	_, err = s.d.Auth.ChangeRole(rq.R.Context(), rq.Target.ID, role)
	switch {
	case errors.Is(err, auth.ErrLastAdmin):
		return s.settingsRefused(w, rq, "role", err.Error())
	case err != nil:
		return s.actionFailed(w, rq, "role", roleFailed, "Changing a role failed", err)
	}
	return s.settingsDone(w, rq, "Role updated.")
}

// deactivateUser is UserManagementController::deactivate.
func (s *Server) deactivateUser(w http.ResponseWriter, rq *Request) error {
	if rq.Target.ID == rq.User.ID {
		return s.settingsRefused(w, rq, "deactivate", "You cannot deactivate yourself.")
	}
	err := s.d.Auth.Deactivate(rq.R.Context(), rq.Target.ID)
	switch {
	case errors.Is(err, auth.ErrLastActiveAdmin):
		return s.settingsRefused(w, rq, "deactivate", err.Error())
	case err != nil:
		return s.actionFailed(w, rq, "deactivate", deactivateFailed, "Deactivating a user failed", err)
	}
	return s.settingsDone(w, rq, "User deactivated.")
}

// reactivateUser is UserManagementController::reactivate.
func (s *Server) reactivateUser(w http.ResponseWriter, rq *Request) error {
	if err := s.d.Auth.Reactivate(rq.R.Context(), rq.Target.ID); err != nil {
		return err
	}
	return s.settingsDone(w, rq, "User reactivated.")
}
