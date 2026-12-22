package mail_test

import (
	"context"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/MaintainerResolver*Test.php and
// MaintainerFallbackExcludes*Test.php. Resolution is mail.Maintainer, the
// fallback list store.ErrorMailRecipients, and the discovered address is
// saved by the error mail that reached it.

func resolve(t *testing.T, a *testkit.App, env string) string {
	t.Helper()
	return mail.Maintainer(context.Background(), a.Store.Read(), env)
}

func fallbackList(t *testing.T, a *testkit.App) []string {
	t.Helper()
	got, err := store.ErrorMailRecipients(context.Background(), a.Store.Read())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// discover logs an error with nobody configured, so that the handler saves
// whom it reached.
func discover(t *testing.T, a *testkit.App, message string) {
	t.Helper()
	a.Logger.Error(message)
	a.DrainErrorMail(t)
}

func TestMaintainerFallbackExcludesDeactivated_ExcludesDeactivatedUsersFromTheMaintainerFallbackList(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "deactivated@example.com", store.RoleMember, testkit.Deactivated())
	a.CreateUser(t, "active@example.com", store.RoleMember)
	if got := fallbackList(t, a); !slices.Equal(got, []string{"active@example.com"}) {
		t.Errorf("list %v", got)
	}
}

func TestMaintainerFallbackExcludesPendingInvitees_ExcludesPendingInviteesFromTheMaintainerFallbackList(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "accepted@example.com", store.RoleMember)
	invite(t, a, a.CreateUser(t, "pending@example.com", store.RoleMember).ID, false)
	if got := fallbackList(t, a); !slices.Equal(got, []string{"accepted@example.com"}) {
		t.Errorf("list %v", got)
	}
}

func TestMaintainerFallbackExcludesPendingInvitees_IncludesAUserOnceTheirInviteHasBeenAccepted(t *testing.T) {
	a := errorApp(t, "")
	invite(t, a, a.CreateUser(t, "now-accepted@example.com", store.RoleMember).ID, true)
	if got := fallbackList(t, a); !slices.Equal(got, []string{"now-accepted@example.com"}) {
		t.Errorf("list %v", got)
	}
}

func TestMaintainerResolverPriority_DoesNotLetAutoDiscoveredFallbackOverrideAConfiguredEnvValue(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "fallback@example.com", store.RoleMember)
	discover(t, a, "boom")
	if got := resolve(t, a, "env@example.com"); got != "env@example.com" {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverPriority_UsesAutoDiscoveredFallbackWhenNeitherAdminConfiguredNorEnvValueExists(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "discovered@example.com", store.RoleMember)
	saveSetting(t, a, mail.DiscoveredMaintainerSetting, "discovered@example.com")
	if got := resolve(t, a, ""); got != "discovered@example.com" {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverPriority_StillPrefersAdminConfiguredValueOverBothEnvAndAutoDiscovered(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "fallback@example.com", store.RoleMember)
	saveSetting(t, a, mail.DiscoveredMaintainerSetting, "fallback@example.com")
	saveSetting(t, a, mail.MaintainerSetting, "admin@example.com")
	if got := resolve(t, a, "env@example.com"); got != "admin@example.com" {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverPriority_WritesTheAutoDiscoveredEmailToADifferentKeyThanTheAdminConfiguredOne(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "discovered@example.com", store.RoleMember)
	discover(t, a, "boom")
	if got := setting(t, a, mail.MaintainerSetting); got != "" {
		t.Errorf("maintainer %q", got)
	}
	if got := setting(t, a, mail.DiscoveredMaintainerSetting); got != "discovered@example.com" {
		t.Errorf("discovered %q", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_Resolve_ReturnsMAINTAINEREMAILWhenConfigured(t *testing.T) {
	if got := resolve(t, errorApp(t, ""), admin); got != admin {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_Resolve_ReturnsStoredAppSettingWhenNoEnvVar(t *testing.T) {
	a := errorApp(t, "")
	saveSetting(t, a, mail.MaintainerSetting, "stored@example.com")
	if got := resolve(t, a, ""); got != "stored@example.com" {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_Resolve_ReturnsNullWhenNeitherEnvNorSettingExists(t *testing.T) {
	if got := resolve(t, errorApp(t, ""), ""); got != "" {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_Resolve_PrefersStoredSettingOverEnvVarUIWins(t *testing.T) {
	a := errorApp(t, "")
	saveSetting(t, a, mail.MaintainerSetting, "stored@example.com")
	if got := resolve(t, a, "env@example.com"); got != "stored@example.com" {
		t.Errorf("resolved %q", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_Resolve_TreatsEmptyStringEnvVarAsUnset(t *testing.T) {
	a := errorApp(t, "")
	if a.Config.Mail.MaintainerEmail != "" || resolve(t, a, a.Config.Mail.MaintainerEmail) != "" {
		t.Errorf("env %q", a.Config.Mail.MaintainerEmail)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_GetUserEmailsInOrder_ReturnsUserEmailsOrderedById(t *testing.T) {
	a := errorApp(t, "")
	want := []string{"first@example.com", "second@example.com", "third@example.com"}
	for _, email := range want {
		a.CreateUser(t, email, store.RoleMember)
	}
	if got := fallbackList(t, a); !slices.Equal(got, want) {
		t.Errorf("list %v", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_GetUserEmailsInOrder_ReturnsEmptyArrayWhenNoUsersExist(t *testing.T) {
	if got := fallbackList(t, errorApp(t, "")); len(got) != 0 {
		t.Errorf("list %v", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_SaveDiscoveredEmail_StoresTheEmailInAppSettingsUnderTheAutoDiscoveryKey(t *testing.T) {
	a := errorApp(t, "")
	a.CreateUser(t, "discovered@example.com", store.RoleMember)
	discover(t, a, "boom")
	if got := setting(t, a, mail.DiscoveredMaintainerSetting); got != "discovered@example.com" {
		t.Errorf("discovered %q", got)
	}
	if got := setting(t, a, mail.MaintainerSetting); got != "" {
		t.Errorf("maintainer %q", got)
	}
}

func TestMaintainerResolverService_MaintainerResolverService_SaveDiscoveredEmail_OverwritesAPreviouslyStoredAutoDiscoveredEmail(t *testing.T) {
	a := errorApp(t, "")
	saveSetting(t, a, mail.DiscoveredMaintainerSetting, "old@example.com") // nobody's now
	a.CreateUser(t, "new@example.com", store.RoleMember)
	discover(t, a, "boom")
	if got := setting(t, a, mail.DiscoveredMaintainerSetting); got != "new@example.com" {
		t.Errorf("discovered %q", got)
	}
}
