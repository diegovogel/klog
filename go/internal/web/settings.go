package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// The settings page and what its actions share (SettingsController).

// SettingsPage is settings/index.
type SettingsPage struct {
	Page
	Account       AccountView
	Password      ErrorsView // the "password" bag
	LogoutOthers  ErrorsView // the "logout_others" bag
	TwoFactor     TwoFactorView
	RecoveryCodes []string // flashed by the previous request
	AdminErrors   []string
	Admin         *AdminView // the admin sections; nil leaves them out
}

// AccountView is the account form: its two values and the "account" bag.
type AccountView struct {
	Name, Email string
	Errors      ErrorsView
}

// TwoFactorView is the two-factor section. MethodLabel, CodesLeft and
// CodesTotal are shown when Enabled.
type TwoFactorView struct {
	Enabled               bool
	MethodLabel           string
	CodesLeft, CodesTotal int
}

// AdminView is the admin sections of the settings page.
type AdminView struct {
	MaintainerValue   string
	MaintainerFromEnv bool
	RememberDays      string
	Screenshots       ScreenshotsView
	Invite            InviteView
	Users             []UserRow
}

// ScreenshotsView is the screenshots section. Message is the text of the
// last check's status.
type ScreenshotsView struct {
	Enabled, Ready, InProgress, Failed, Stuck, ShowWarning bool
	Message                                                string
}

// InviteView is the invite form: its old values when it was refused.
type InviteView struct {
	Name, Email, SelectedRole string
	Errors                    ErrorsView // the "invite" bag
}

// UserRow is one row of the users table. Invited is an invite not yet
// accepted.
type UserRow struct {
	ID                         int64
	Name, Email, Role          string
	Deactivated, Invited, Self bool
}

// adminErrorKeys are the default bag's keys the page lists at its top.
var adminErrorKeys = []string{"invite", "role", "deactivate", "screenshots"}

// showSettings is SettingsController::show.
func (s *Server) showSettings(w http.ResponseWriter, rq *Request) error {
	u := *rq.User
	page := SettingsPage{Page: s.page(rq, "")}

	account := rq.Session.Errors("account")
	page.Account = AccountView{Name: u.Name, Email: u.Email, Errors: ErrorsView{e: account}}
	if !account.Empty() {
		page.Account.Name, page.Account.Email = page.Old.Get("name"), page.Old.Get("email")
	}
	page.Password = ErrorsView{e: rq.Session.Errors("password")}
	page.LogoutOthers = ErrorsView{e: rq.Session.Errors("logout_others")}

	if auth.TwoFactorEnabled(u) {
		left, err := s.d.Auth.RecoveryCodesLeft(u)
		if err != nil {
			return err
		}
		label := "Authenticator app"
		if auth.UsesTwoFactorMethod(u, store.TwoFactorEmail) {
			label = "Email"
		}
		page.TwoFactor = TwoFactorView{Enabled: true, MethodLabel: label, CodesLeft: left, CodesTotal: s.d.Auth.RecoveryCodeTotal()}
	}
	page.RecoveryCodes = s.flashedCodes(rq)

	errs := rq.Session.Errors("default")
	for _, key := range adminErrorKeys {
		page.AdminErrors = append(page.AdminErrors, errs.Get(key)...)
	}
	// Only an admin's page reads the other users and the settings.
	if u.Role == store.RoleAdmin {
		admin, err := s.adminView(rq, page.Old)
		if err != nil {
			return err
		}
		page.Admin = &admin
	}
	return s.render(w, rq, http.StatusOK, "settings/index", page)
}

// adminView is what SettingsController::show reads for an admin. old is the
// flashed input, which the fields of a refused form keep.
func (s *Server) adminView(rq *Request, old OldView) (AdminView, error) {
	ctx := rq.R.Context()
	env := s.d.Config.Mail.MaintainerEmail
	v := AdminView{
		MaintainerFromEnv: env != "",
		MaintainerValue:   tmplOld(old, "maintainer_email", mail.Maintainer(ctx, s.d.DB.Read(), env)),
		RememberDays:      tmplOld(old, "remember_days", strconv.Itoa(s.d.Auth.RememberDays(ctx))),
		Invite:            InviteView{SelectedRole: string(store.RoleMember), Errors: ErrorsView{e: rq.Session.Errors("invite")}},
	}
	if v.Invite.Errors.Any() {
		v.Invite.Name, v.Invite.Email = old.Get("name"), old.Get("email")
		// PHP compares the role with ===, so only a string selects one.
		v.Invite.SelectedRole = old.String("role")
	}

	var err error
	if v.Screenshots, err = s.screenshotsView(ctx); err != nil {
		return AdminView{}, err
	}
	users, err := store.SettingsUsers(ctx, s.d.DB.Read())
	if err != nil {
		return AdminView{}, err
	}
	for _, u := range users {
		v.Users = append(v.Users, UserRow{
			ID: u.ID, Name: u.Name, Email: u.Email, Role: string(u.Role),
			Deactivated: u.DeactivatedAt.Valid,
			Invited:     u.Invited && !u.InviteAcceptedAt.Valid,
			Self:        u.ID == rq.User.ID,
		})
	}
	return v, nil
}

// settingsDone is redirect()->route('settings')->with('success', $text).
func (s *Server) settingsDone(w http.ResponseWriter, rq *Request, text string) error {
	if err := rq.Session.Flash("success", text); err != nil {
		return err
	}
	return s.redirect(w, rq, "/settings")
}

// renewError answers an error of a step that moves the session to a new id.
// A session an earlier revocation killed is logged out, as its next request
// would be. A row that is gone was renewed by a request running beside this
// one (a form sent twice): nothing was written. PHP sends the second request
// on as it did the first, so this does too, to done; it sends no cookie,
// which would replace the new one the other answer set (D112).
func (s *Server) renewError(w http.ResponseWriter, rq *Request, err error, done string) error {
	switch {
	case errors.Is(err, session.ErrEpochMoved):
		return s.kick(w, rq)
	case errors.Is(err, session.ErrGone):
		rq.st.noSession = true
		return s.redirect(w, rq, done)
	}
	return err
}

// The session keys and seal labels of what only this page may show. A sealed
// value opens only in the session it was sealed for, so the session table
// holds neither codes nor a secret in plain text.
const (
	keyRecoveryCodes   = "recovery_codes"
	labelRecoveryCodes = "session-recovery-codes"
)

// flashCodes is ->with('recovery_codes', $codes): the next request shows
// them once. Call it after the session has its final id.
func (s *Server) flashCodes(rq *Request, codes []string) error {
	b, err := json.Marshal(codes)
	if err != nil {
		return err
	}
	sealed, err := s.d.Auth.SealForSession(labelRecoveryCodes, rq.Session.Binding(), b)
	if err != nil {
		return err
	}
	return rq.Session.Flash(keyRecoveryCodes, sealed)
}

func (s *Server) flashedCodes(rq *Request) []string {
	sealed, ok := sessionString(rq, keyRecoveryCodes)
	if !ok {
		return nil
	}
	var codes []string
	plain, ok := s.d.Auth.OpenForSession(labelRecoveryCodes, rq.Session.Binding(), sealed)
	if !ok || json.Unmarshal(plain, &codes) != nil {
		s.d.Logger.LogAttrs(rq.R.Context(), slog.LevelWarn, "the flashed recovery codes did not open")
		return nil
	}
	return codes
}

// sessionString is a session value that is a string.
func sessionString(rq *Request, key string) (string, bool) {
	raw, ok := rq.Session.Get(key)
	var v string
	if !ok || json.Unmarshal(raw, &v) != nil {
		return "", false
	}
	return v, true
}
