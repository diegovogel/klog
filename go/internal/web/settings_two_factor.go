package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// The two-factor section's actions (TwoFactorSettingsController). The
// authenticator is always available: it needs no add-on in Go.

const (
	keyPendingSecret    = "pending_totp"
	labelPendingSecret  = "session-pending-totp"
	keyTOTPAuthorizedAt = "totp_authorized_at"
	// setupAuthorizedSeconds is how long after the password step the setup
	// page and its confirm are open (D5).
	setupAuthorizedSeconds = 600
	setupPath              = "/settings/two-factor/authenticator/setup"
)

// pendingSecret is the authenticator secret being set up, "" when the session
// holds none that opens.
func (s *Server) pendingSecret(rq *Request) string {
	sealed, ok := sessionString(rq, keyPendingSecret)
	if !ok {
		return ""
	}
	plain, ok := s.d.Auth.OpenForSession(labelPendingSecret, rq.Session.Binding(), sealed)
	if !ok {
		return ""
	}
	return string(plain)
}

func (s *Server) putPendingSecret(rq *Request, secret string) error {
	sealed, err := s.d.Auth.SealForSession(labelPendingSecret, rq.Session.Binding(), []byte(secret))
	if err != nil {
		return err
	}
	return rq.Session.Put(keyPendingSecret, sealed)
}

// carryPendingSecret reads the pending secret before a step that gives the
// session a new id, and returns what seals it for that id: PHP's session
// data survives the change.
func (s *Server) carryPendingSecret(rq *Request) func() error {
	secret := s.pendingSecret(rq)
	return func() error {
		if secret == "" {
			return nil
		}
		return s.putPendingSecret(rq, secret)
	}
}

// renewSession is session()->migrate(true) on its own.
func (s *Server) renewSession(rq *Request) error {
	return s.d.DB.Write(rq.R.Context(), func(tx *store.Tx) error {
		return s.d.Sessions.Migrate(tx, rq.Session)
	})
}

// turnOn is enable and passChallenge: it turns two-factor on and, in the same
// Write, gives the session a new id that has passed the challenge, so the
// next page does not ask for a code and the recovery codes get shown.
func (s *Server) turnOn(rq *Request, m store.TwoFactorMethod, secret string) ([]string, error) {
	passed := rq.Session.TwoFactorOK
	codes, err := s.d.Auth.EnableTwoFactor(rq.R.Context(), rq.User.ID, m, secret, func(tx *store.Tx) error {
		rq.Session.TwoFactorOK = true
		return s.d.Sessions.Migrate(tx, rq.Session)
	})
	if err != nil {
		rq.Session.TwoFactorOK = passed
	}
	return codes, err
}

// parseEnable is the rules of TwoFactorSettingsController::enable.
func parseEnable(in validate.Input, current validate.Rule) (store.TwoFactorMethod, error) {
	v := validate.New(in)
	v.Field("method", validate.Required, validate.In(string(store.TwoFactorEmail), string(store.TwoFactorAuthenticator)))
	v.Field("password", validate.Bail, validate.Required, validate.String, current)
	if v.Fails() {
		return "", &ValidationError{Bag: "default", Errors: v.Errors()}
	}
	method, _ := in.Get("method")
	return store.TwoFactorMethod(method.Str), nil
}

// enableTwoFactor is TwoFactorSettingsController::enable. Email codes are on
// at once; the authenticator goes to its setup page, which this password
// opens for ten minutes.
func (s *Server) enableTwoFactor(w http.ResponseWriter, rq *Request) error {
	method, err := parseEnable(rq.Input, s.currentPassword(rq.R.Context(), *rq.User))
	if err != nil {
		return err
	}
	switch method {
	case store.TwoFactorAuthenticator:
		if err := s.renewSession(rq); err != nil {
			return s.renewError(w, rq, err, setupPath)
		}
		// A secret nobody has seen yet.
		rq.Session.Forget(keyPendingSecret)
		if err := rq.Session.Put(keyTOTPAuthorizedAt, s.d.Now().Unix()); err != nil {
			return err
		}
		return s.redirect(w, rq, setupPath)
	case store.TwoFactorEmail:
		reseal := s.carryPendingSecret(rq)
		codes, err := s.turnOn(rq, method, "")
		if err != nil {
			return s.renewError(w, rq, err, "/settings")
		}
		if err := errors.Join(reseal(), s.flashCodes(rq, codes)); err != nil {
			return err
		}
		return s.settingsDone(w, rq, "Two-factor authentication has been enabled.")
	}
	// In() compares as PHP does, so only these two values reach here.
	return errors.New("web: an unknown two-factor method passed validation")
}

// disableTwoFactor is TwoFactorSettingsController::disable.
func (s *Server) disableTwoFactor(w http.ResponseWriter, rq *Request) error {
	ctx, u := rq.R.Context(), *rq.User
	if _, err := parsePasswordOnly(rq.Input, "default", "", s.currentPassword(ctx, u)); err != nil {
		return err
	}
	if err := s.d.Auth.DisableTwoFactor(ctx, u.ID); err != nil {
		return err
	}
	http.SetCookie(w, s.d.Sessions.ForgetCookie(auth.DeviceCookie, rq.HTTPS))
	return s.settingsDone(w, rq, "Two-factor authentication has been disabled.")
}

// regenerateRecoveryCodes is
// TwoFactorSettingsController::regenerateRecoveryCodes. The session gets a
// new id with the codes, so a copy of the old cookie does not read them.
func (s *Server) regenerateRecoveryCodes(w http.ResponseWriter, rq *Request) error {
	ctx, u := rq.R.Context(), *rq.User
	if _, err := parsePasswordOnly(rq.Input, "default", "", s.currentPassword(ctx, u)); err != nil {
		return err
	}
	reseal := s.carryPendingSecret(rq)
	codes, err := s.d.Auth.RegenerateRecoveryCodes(ctx, u.ID, func(tx *store.Tx) error {
		return s.d.Sessions.Migrate(tx, rq.Session)
	})
	if err != nil {
		return s.renewError(w, rq, err, "/settings")
	}
	if err := errors.Join(reseal(), s.flashCodes(rq, codes)); err != nil {
		return err
	}
	return s.settingsDone(w, rq, "Recovery codes have been regenerated.")
}

// AuthenticatorSetupPage is settings/two-factor-authenticator-setup.
type AuthenticatorSetupPage struct {
	Page
	Secret string
	QR     QRView
}

// QRView is a QR code as components/qr draws it: a square of Size modules,
// the quiet zone included, Side pixels wide, its dark runs in Path.
type QRView struct {
	Size, Side int
	Path       string
}

// qrView draws a QR matrix, without a quiet zone, as one path inside one of
// four modules.
func qrView(m [][]bool) QRView {
	const quiet = 4
	size := len(m) + 2*quiet
	var path strings.Builder
	for y, row := range m {
		for x := 0; x < len(row); x++ {
			if !row[x] {
				continue
			}
			run := 1
			for x+run < len(row) && row[x+run] {
				run++
			}
			n := strconv.Itoa(run)
			path.WriteString("M" + strconv.Itoa(x+quiet) + " " + strconv.Itoa(y+quiet) + "h" + n + "v1h-" + n + "z")
			x += run
		}
	}
	return QRView{Size: size, Side: max(240, 2*size), Path: path.String()}
}

// setupOpen reports whether the password step was at most ten minutes ago.
func (s *Server) setupOpen(rq *Request) bool {
	raw, ok := rq.Session.Get(keyTOTPAuthorizedAt)
	if !ok {
		return false
	}
	at, err := strconv.ParseInt(string(raw), 10, 64)
	return err == nil && s.d.Now().Unix()-at <= setupAuthorizedSeconds
}

func (s *Server) askForPasswordAgain(w http.ResponseWriter, rq *Request) error {
	if err := rq.Session.Flash("error", "Enter your password again to set up an authenticator app."); err != nil {
		return err
	}
	return s.redirect(w, rq, "/settings")
}

// showAuthenticatorSetup is TwoFactorSettingsController::showAuthenticatorSetup.
// A reload shows the same secret.
func (s *Server) showAuthenticatorSetup(w http.ResponseWriter, rq *Request) error {
	if !s.setupOpen(rq) {
		return s.askForPasswordAgain(w, rq)
	}
	secret := s.pendingSecret(rq)
	if secret == "" {
		fresh, err := auth.NewTOTPSecret(s.d.Rand)
		if err != nil {
			return err
		}
		if err := s.putPendingSecret(rq, fresh); err != nil {
			return err
		}
		secret = fresh
	}
	matrix, err := auth.QRMatrix(auth.TOTPURI(s.d.Config.AppName, rq.User.Email, secret))
	if err != nil {
		return err
	}
	return s.render(w, rq, http.StatusOK, "settings/two-factor-authenticator-setup",
		AuthenticatorSetupPage{Page: s.page(rq, ""), Secret: secret, QR: qrView(matrix)})
}

// parseConfirm is the rules of
// TwoFactorSettingsController::confirmAuthenticator.
func parseConfirm(in validate.Input) (string, error) {
	v := validate.New(in)
	v.Field("code", validate.Required, validate.String, validate.Size(6))
	if v.Fails() {
		return "", &ValidationError{Bag: "default", Errors: v.Errors()}
	}
	code, _ := in.String("code")
	return code, nil
}

// confirmAuthenticator is TwoFactorSettingsController::confirmAuthenticator:
// a code of the secret the setup page showed turns the method on.
func (s *Server) confirmAuthenticator(w http.ResponseWriter, rq *Request) error {
	code, err := parseConfirm(rq.Input)
	if err != nil {
		return err
	}
	if !s.setupOpen(rq) {
		return s.askForPasswordAgain(w, rq)
	}
	secret := s.pendingSecret(rq)
	if secret == "" || !auth.TOTPVerify(secret, code, s.d.Now()) {
		flashError(rq, "code", "The provided code is invalid. Please try again.")
		return s.back(w, rq)
	}
	codes, err := s.turnOn(rq, store.TwoFactorAuthenticator, secret)
	if err != nil {
		return s.renewError(w, rq, err, "/settings")
	}
	rq.Session.Forget(keyPendingSecret)
	rq.Session.Forget(keyTOTPAuthorizedAt)
	if err := s.flashCodes(rq, codes); err != nil {
		return err
	}
	return s.settingsDone(w, rq, "Authenticator app has been configured.")
}
