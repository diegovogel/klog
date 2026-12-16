package web_test

import (
	"strings"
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

// Logout and the user-active kick forget klog_remember only when the
// request sent a value shaped like one the app issues. PHP's EncryptCookies
// turns a value that does not decrypt into null, so the guard sees no
// recaller and forgets nothing; a value that decrypts is forgotten whether
// or not it still matches a user.
func TestRemember_ForgottenOnlyWhenItParses(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	stale := a.Auth().RememberValue(a.User(t, u.ID))
	cases := []struct {
		value     string
		forgotten bool
	}{
		{"garbage", false},
		{"0", false},
		{"1|not-base64", false},
		{stale + "x", false},
		{stale, true},
		// The right shape under another user's id: no user matches it, and it
		// is still forgotten, as a cookie that decrypts is in PHP.
		{"999" + stale[strings.IndexByte(stale, '|'):], true},
	}
	for _, c := range cases {
		cl := probeClient(t, a)
		cl.ActingAs(u)
		cl.SetCookie(auth.RememberCookie, c.value)
		res := cl.Post("/logout", nil).RedirectsTo("/login")
		ck, ok := res.Cookie(auth.RememberCookie)
		if ok != c.forgotten || (ok && ck.MaxAge >= 0) {
			t.Errorf("logout with %q: Set-Cookie %v, want forgotten %v", c.value, ck, c.forgotten)
		}

		kicked := probeClient(t, a)
		kicked.ActingAs(u, testkit.AuthEpoch(-1))
		kicked.SetCookie(auth.RememberCookie, c.value)
		res = kicked.Get("/probe").RedirectsTo("/login")
		if ck, ok := res.Cookie(auth.RememberCookie); ok != c.forgotten {
			t.Errorf("kick with %q: Set-Cookie %v, want forgotten %v", c.value, ck, c.forgotten)
		}
	}
}
