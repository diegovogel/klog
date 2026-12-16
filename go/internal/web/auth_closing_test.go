package web_test

import (
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The TwoFactorChallengeTest rows that needed both the challenge and the
// login handlers.

// Device A's remembered-device cookie still passes the challenge after a
// second device was remembered: each device has its own row.
func TestTwoFactorChallenge_TwoFactorChallenge_MiddlewareRedirect_KeepsDeviceAVerifiedAfterDeviceBLogsInWithRemember(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	deviceA := tfaRemember(t, a, u)
	tfaRemember(t, a, u)

	cl := tfaPending(t, a, u)
	cl.SetCookie(auth.DeviceCookie, deviceA)
	cl.Get("/probe").Status(200)
}

// Logout is reachable from the challenge: it sits at the Auth level, below
// the two-factor step.
func TestTwoFactorChallenge_TwoFactorChallenge_LogoutAccess_AllowsLogoutWithoutCompleting2faChallenge(t *testing.T) {
	a := testkit.New(t)
	u := tfaUser(t, a, store.TwoFactorEmail)
	cl := tfaPending(t, a, u)
	cl.Post("/logout", nil).RedirectsTo("/login")
	if id := cl.Session().UserID; id != 0 {
		t.Errorf("still signed in as user %d", id)
	}
	cl.Get("/probe").RedirectsTo("/login")
}
