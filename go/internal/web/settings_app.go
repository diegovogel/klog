package web

import (
	"net/http"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// The application settings an admin saves (AppSettingsController).

// parseMaintainerEmail is UpdateMaintainerEmailRequest. Blank or absent is
// NULL, which leaves the environment's address in charge.
func parseMaintainerEmail(in validate.Input) (store.Text, error) {
	v := validate.New(in)
	v.Field("maintainer_email", validate.Nullable, validate.Email, validate.Max(255))
	if v.Fails() {
		return store.Text{}, &ValidationError{Errors: v.Errors()}
	}
	if email, ok := in.String("maintainer_email"); ok && email != "" {
		return store.NewText(email), nil
	}
	return store.Text{}, nil
}

// updateMaintainerEmail is AppSettingsController::updateMaintainerEmail.
func (s *Server) updateMaintainerEmail(w http.ResponseWriter, rq *Request) error {
	email, err := parseMaintainerEmail(rq.Input)
	if err != nil {
		return err
	}
	err = s.d.DB.Write(rq.R.Context(), func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, mail.MaintainerSetting, email, s.d.Now())
	})
	if err != nil {
		return err
	}
	return s.settingsDone(w, rq, "Maintainer email updated.")
}

// parseRememberDays is UpdateTwoFactorExpirationRequest, with the
// controller's (int) cast.
func parseRememberDays(in validate.Input) (int, error) {
	v := validate.New(in)
	v.Field("remember_days", validate.Required, validate.Integer, validate.Min(1), validate.Max(365))
	if v.Fails() {
		return 0, &ValidationError{Errors: v.Errors()}
	}
	val, _ := in.Get("remember_days")
	return int(sanitize.PHPInt(scalarString(val))), nil
}

// updateTwoFactorExpiration is
// AppSettingsController::updateTwoFactorExpiration.
func (s *Server) updateTwoFactorExpiration(w http.ResponseWriter, rq *Request) error {
	days, err := parseRememberDays(rq.Input)
	if err != nil {
		return err
	}
	if err := s.d.Auth.SaveRememberDays(rq.R.Context(), days); err != nil {
		return err
	}
	return s.settingsDone(w, rq, "Two-factor expiration updated.")
}
