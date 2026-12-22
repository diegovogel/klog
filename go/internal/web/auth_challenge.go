package web

import (
	"errors"
	"net/http"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// The two-factor challenge (TwoFactorChallengeController, architecture
// 5.4). Its rows are Auth level: the two-factor step does not run on them,
// so a remembered device does not count here, and a user stuck at the
// challenge can still reach it and log out.

const (
	msgTooManyChallenges = "Too many attempts. Please wait before trying again."
	msgInvalidCode       = "The provided code is invalid."
	msgCodeResent        = "A new code has been sent to your email."
	msgCodeNotResent     = "The code could not be sent. Use a recovery code, or try again later."
)

// showChallenge is TwoFactorChallengeController::show: home when there is
// nothing to challenge; for the email method a new code is issued and
// mailed on every load; then the page, which says so when the mail failed.
func (s *Server) showChallenge(w http.ResponseWriter, rq *Request) error {
	u := *rq.User
	if !auth.TwoFactorEnabled(u) || rq.Session.TwoFactorOK {
		return s.redirect(w, rq, "/")
	}
	email := auth.UsesTwoFactorMethod(u, store.TwoFactorEmail)
	sendFailed := false
	if email {
		sent, err := s.mailCode(rq, u)
		if err != nil {
			return err
		}
		sendFailed = !sent
	}
	return s.render(w, rq, http.StatusOK, "auth/two-factor-challenge", ChallengePage{
		Page:         s.page(rq, ""),
		Email:        email,
		SendFailed:   sendFailed,
		RememberDays: s.d.Auth.RememberDays(rq.R.Context()),
	})
}

// mailCode is TwoFactorChallengeController::sendEmailCode: a code that
// cannot be mailed is logged (report()) and answers false. A code that
// cannot be issued is still a 500.
func (s *Server) mailCode(rq *Request, u store.User) (sent bool, err error) {
	err = s.d.Auth.SendEmailCode(rq.R.Context(), u)
	if errors.Is(err, auth.ErrCodeNotSent) {
		s.logError(rq, err)
		return false, nil
	}
	return err == nil, err
}

// challengeForm is TwoFactorChallengeRequest's validated input.
type challengeForm struct {
	Code               string
	Recovery, Remember bool
}

// parseChallenge is TwoFactorChallengeRequest::rules, then the controller's
// $request->boolean() reads (filter_var's boolean).
func parseChallenge(in validate.Input) (challengeForm, error) {
	v := validate.New(in)
	v.Field("code", validate.Required, validate.String)
	v.Field("recovery", validate.Sometimes, validate.Boolean)
	v.Field("remember", validate.Sometimes, validate.Boolean)
	if v.Fails() {
		return challengeForm{}, &ValidationError{Bag: "default", Errors: v.Errors()}
	}
	code, _ := in.String("code")
	recovery, _ := in.Get("recovery")
	remember, _ := in.Get("remember")
	return challengeForm{Code: code, Recovery: validate.FilterBool(recovery), Remember: validate.FilterBool(remember)}, nil
}

// verifyChallenge is TwoFactorChallengeController::verify. The attempt is
// counted before any code is checked (auth.ReserveChallenge, D18), so a
// failure needs no further write. Success clears the count, marks the
// session (no new id, 5.2; a save of the same session from a request that
// loaded it earlier cannot clear the mark, D58), remembers the device when
// asked, and goes to the intended URL or "/".
func (s *Server) verifyChallenge(w http.ResponseWriter, rq *Request) error {
	f, err := parseChallenge(rq.Input)
	if err != nil {
		return err
	}
	ctx := rq.R.Context()
	u := *rq.User
	allowed, err := s.d.Auth.ReserveChallenge(ctx, u.ID)
	if err != nil {
		return err
	}
	if !allowed {
		return s.refuseCode(w, rq, msgTooManyChallenges, f.Recovery)
	}
	var verified bool
	if f.Recovery {
		verified, err = s.d.Auth.SpendRecoveryCode(ctx, u, f.Code)
	} else {
		verified, err = s.d.Auth.Verify(ctx, u, f.Code)
	}
	if err != nil {
		return err
	}
	if !verified {
		return s.refuseCode(w, rq, msgInvalidCode, f.Recovery)
	}
	if err := s.d.Auth.ClearChallenge(ctx, u.ID); err != nil {
		return err
	}
	rq.Session.TwoFactorOK = true
	if f.Remember {
		token, days, err := s.d.Auth.RememberDevice(ctx, u.ID)
		if err != nil {
			return err
		}
		// cookie('two_factor_remember', $token, $days * 24 * 60)
		http.SetCookie(w, s.d.Sessions.NewCookie(auth.DeviceCookie, token, time.Duration(days)*24*time.Hour, rq.HTTPS))
	}
	return s.redirectIntended(w, rq, "/")
}

// refuseCode is TwoFactorChallengeController::refuse: back to the form in the
// mode it was sent in. In the other mode the next recovery code would be
// refused as a verification code.
func (s *Server) refuseCode(w http.ResponseWriter, rq *Request, message string, recovery bool) error {
	var old validate.Input
	old.Set("recovery", validate.Value{Kind: validate.KindBool, Bool: recovery})
	rq.Session.FlashInput(old)
	return s.backWithCodeError(w, rq, message)
}

// backWithCodeError is back()->withErrors(['code' => $message]): no old
// input is flashed.
func (s *Server) backWithCodeError(w http.ResponseWriter, rq *Request, message string) error {
	flashError(rq, "code", message)
	return s.back(w, rq)
}

// resendCode is TwoFactorChallengeController::resend: a new code is mailed
// only to a user with two-factor enabled by email, and every request goes
// back with the same status, except one whose mail failed.
func (s *Server) resendCode(w http.ResponseWriter, rq *Request) error {
	u := *rq.User
	if auth.TwoFactorEnabled(u) && auth.UsesTwoFactorMethod(u, store.TwoFactorEmail) {
		sent, err := s.mailCode(rq, u)
		if err != nil {
			return err
		}
		if !sent {
			return s.backWithCodeError(w, rq, msgCodeNotResent)
		}
	}
	if err := rq.Session.Flash("status", msgCodeResent); err != nil {
		return err
	}
	return s.back(w, rq)
}
