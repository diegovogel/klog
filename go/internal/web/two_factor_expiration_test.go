package web_test

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/Settings/TwoFactorChallengeRespectsConfiguredExpirationTest.php.
// The tests write app_settings as saveRememberDays does; the route that
// calls it is tested in settings_app_test.go.

// tfaSaveRememberDays is TwoFactorConfigService::saveRememberDays for a
// value already inside 1 to 365.
func tfaSaveRememberDays(t *testing.T, a *testkit.App, days string) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, "two_factor_remember_days", store.NewText(days), a.Clock().Now())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTwoFactorChallengeRespectsConfiguredExpiration_UsesTheAdminConfiguredRememberDurationForTheCookieAndDBToken(t *testing.T) {
	a := testkit.New(t)
	tfaSaveRememberDays(t, a, "3")
	u := tfaUser(t, a, store.TwoFactorEmail)
	code := tfaIssue(t, a, u)

	res := tfaPending(t, a, u).Post(tfaChallenge, url.Values{"code": {code}, "remember": {"1"}})
	if res.Code != 302 {
		t.Fatalf("status %d", res.Code)
	}

	// DB side: the device row expires in 3 days.
	var expires string
	if err := a.Store.Read().QueryRowContext(context.Background(),
		`SELECT expires_at FROM two_factor_remembered_devices WHERE user_id = ?`, u.ID).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	now := a.Clock().Now()
	want := now.AddDate(0, 0, 3)
	got, err := time.ParseInLocation(time.DateTime, expires, time.UTC)
	if err != nil || got.Before(want.Add(-time.Minute)) || got.After(want.Add(time.Minute)) {
		t.Errorf("expires_at %q, want about %v (%v)", expires, want, err)
	}

	// Cookie side: its expiry matches.
	ck, ok := res.Cookie(auth.DeviceCookie)
	if !ok {
		t.Fatal("no two_factor_remember cookie")
	}
	if ck.Expires.Before(want.Add(-time.Minute)) || ck.Expires.After(want.Add(time.Minute)) || ck.MaxAge != 3*24*60*60 {
		t.Errorf("cookie expires %v, max-age %d; want about %v", ck.Expires, ck.MaxAge, want)
	}
}

func TestTwoFactorChallengeRespectsConfiguredExpiration_RendersTheConfiguredRememberDurationOnTheChallengePage(t *testing.T) {
	a := testkit.New(t)
	tfaSaveRememberDays(t, a, "5")
	u := tfaUser(t, a, store.TwoFactorEmail)
	tfaPending(t, a, u).Get(tfaChallenge).Status(200).Contains("Remember this device for 5 days")
}
