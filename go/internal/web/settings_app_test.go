package web_test

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

const (
	maintainerPath = "/settings/maintainer-email"
	daysPath       = "/settings/two-factor-expiration"
)

// setting is one app_settings row's value; ok is false with no row or NULL.
func setting(t *testing.T, a *testkit.App, key string) (string, bool) {
	t.Helper()
	v, ok, err := store.Setting(context.Background(), a.Store.Read(), key)
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// maintainer is who error mail goes to with envValue as MAINTAINER_EMAIL.
func maintainer(a *testkit.App, envValue string) string {
	return mail.Maintainer(context.Background(), a.Store.Read(), envValue)
}

func TestAppSettings_AdminGating_ForbidsNonAdminMembers(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Patch(maintainerPath, url.Values{"maintainer_email": {"foo@bar.com"}}).Status(403)
	cl.Patch(daysPath, url.Values{"remember_days": {"7"}}).Status(403)
	if _, ok := setting(t, a, mail.MaintainerSetting); ok {
		t.Error("a member saved the maintainer")
	}
}

func TestAppSettings_MaintainerEmail_SavesTheMaintainerEmailAndPrefersItOverTheEnvValue(t *testing.T) {
	a := testkit.New(t, testkit.WithEnv("KLOG_MAINTAINER_EMAIL=env@example.com"))
	_, cl := adminClient(t, a)
	cl.Patch(maintainerPath, url.Values{"maintainer_email": {"ui@example.com"}}).RedirectsTo(settingsPage)
	if got, _ := setting(t, a, mail.MaintainerSetting); got != "ui@example.com" {
		t.Errorf("stored %q", got)
	}
	if got := maintainer(a, a.Config.Mail.MaintainerEmail); got != "ui@example.com" {
		t.Errorf("maintainer %q", got)
	}
	cl.Get(settingsPage).Status(200).Contains("Maintainer email updated.").Contains(`value="ui@example.com"`)

	// Blank again leaves the environment's address in charge.
	cl.Patch(maintainerPath, url.Values{"maintainer_email": {""}}).RedirectsTo(settingsPage)
	if _, ok := setting(t, a, mail.MaintainerSetting); ok {
		t.Error("a blank value was stored as a value")
	}
	cl.Get(settingsPage).Status(200).Contains(`value="env@example.com"`)
}

func TestAppSettings_MaintainerEmail_FallsBackToEnvWhenStoredValueIsBlank(t *testing.T) {
	a := testkit.New(t)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.SetSetting(tx.Context(), tx, mail.MaintainerSetting, store.Text{}, a.Clock().Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := maintainer(a, "env@example.com"); got != "env@example.com" {
		t.Errorf("maintainer %q", got)
	}
}

func TestAppSettings_MaintainerEmail_RejectsInvalidEmail(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Patch(maintainerPath, url.Values{"maintainer_email": {"not-an-email"}}).SessionHasErrors("default", "maintainer_email")
	if _, ok := setting(t, a, mail.MaintainerSetting); ok {
		t.Error("stored all the same")
	}
}

// deviceExpiry is the expiry of the user's one remembered device.
func deviceExpiry(t *testing.T, a *testkit.App, userID int64) string {
	t.Helper()
	var at string
	err := a.Store.Read().QueryRowContext(context.Background(),
		`SELECT expires_at FROM two_factor_remembered_devices WHERE user_id = ?`, userID).Scan(&at)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func remember(t *testing.T, a *testkit.App, userID int64) {
	t.Helper()
	token, _, err := a.Auth().RememberDevice(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(token)
}

func TestAppSettings_TwoFactorExpiration_SavesANewValueAndUsesItForNewRememberedDevices(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Patch(daysPath, url.Values{"remember_days": {"7"}}).RedirectsTo(settingsPage)
	if got := a.Auth().RememberDays(context.Background()); got != 7 {
		t.Errorf("remember days %d", got)
	}
	u := a.CreateUser(t, "member@example.com", store.RoleMember)
	remember(t, a, u.ID)
	want := store.FormatTime(a.Clock().Now().Add(7 * 24 * time.Hour))
	if got := deviceExpiry(t, a, u.ID); got != want {
		t.Errorf("expires %s, want %s", got, want)
	}
	cl.Get(settingsPage).Status(200).Contains("Two-factor expiration updated.").Contains(`value="7"`)
}

func TestAppSettings_TwoFactorExpiration_DoesNotRetroactivelyChangeExistingRememberedDevices(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "member@example.com", store.RoleMember)
	remember(t, a, u.ID)
	before := deviceExpiry(t, a, u.ID)
	cl.Patch(daysPath, url.Values{"remember_days": {"1"}}).RedirectsTo(settingsPage)
	if got := a.Auth().RememberDays(context.Background()); got != 1 {
		t.Fatalf("remember days %d", got)
	}
	if got := deviceExpiry(t, a, u.ID); got != before {
		t.Errorf("expires %s, was %s", got, before)
	}
}

func TestAppSettings_TwoFactorExpiration_RejectsOutOfRangeValues(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	for _, v := range []string{"0", "1000"} {
		cl.Patch(daysPath, url.Values{"remember_days": {v}}).SessionHasErrors("default", "remember_days")
		cl.Get(settingsPage).Status(200)
	}
	if _, ok := setting(t, a, "two_factor_remember_days"); ok {
		t.Error("stored all the same")
	}
}

func TestSettings_MaintainerEmailIsAtMost255Characters(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	long := "a@" + strings.Repeat(strings.Repeat("b", 60)+".", 4) + "example.com"
	cl.Patch(maintainerPath, url.Values{"maintainer_email": {long}})
	got := cl.Session().Errors("default").Get("maintainer_email")
	if !slices.Contains(got, "The maintainer email field must not be greater than 255 characters.") {
		t.Errorf("errors %q", got)
	}
}
