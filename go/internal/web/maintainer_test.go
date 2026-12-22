package web_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// mail.Maintainer, which the settings page shows and error mail is sent to.
// Its tests are here because package mail's may not open a database.

func saveAddress(t *testing.T, a *testkit.App, key, value string) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.SetSetting(context.Background(), tx, key, store.NewText(value), a.Clock().Now())
	}); err != nil {
		t.Fatal(err)
	}
}

// TestMaintainer_Order: the saved address, then the env value, then the
// discovered one.
func TestMaintainer_Order(t *testing.T) {
	ctx := context.Background()
	a := testkit.New(t)
	a.CreateUser(t, "found@example.com", store.RoleMember)
	check := func(env, want string) {
		t.Helper()
		if got := mail.Maintainer(ctx, a.Store.Read(), env); got != want {
			t.Errorf("env %q: %q, want %q", env, got, want)
		}
	}
	check("", "")
	check("env@example.com", "env@example.com")
	saveAddress(t, a, mail.DiscoveredMaintainerSetting, "found@example.com")
	check("env@example.com", "env@example.com")
	check("", "found@example.com")
	saveAddress(t, a, mail.MaintainerSetting, "")
	check("", "found@example.com")
	// Neither the saved nor the env address has to be a user's.
	saveAddress(t, a, mail.MaintainerSetting, "saved@example.com")
	check("env@example.com", "saved@example.com")
	check("", "saved@example.com")
	// With no database to read, the env value.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got := mail.Maintainer(cancelled, a.Store.Read(), "env@example.com"); got != "env@example.com" {
		t.Errorf("with a failing database: %q", got)
	}
}

func TestSettingsHardening_DoesNotSendErrorMailToADiscoveredAddressThatNoLongerHasAUser(t *testing.T) {
	for name, change := range map[string]string{
		"deactivated":          `UPDATE users SET deactivated_at = '2026-01-01 00:00:00' WHERE id = ?`,
		"changed their email":  `UPDATE users SET email = 'moved@example.com' WHERE id = ?`,
		"has a pending invite": `INSERT INTO user_invites (user_id, token, expires_at) VALUES (?, 'tok', '2030-01-01 00:00:00')`,
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			u := a.CreateUser(t, "found@example.com", store.RoleMember)
			saveAddress(t, a, mail.DiscoveredMaintainerSetting, u.Email)
			if got := mail.Maintainer(context.Background(), a.Store.Read(), ""); got != u.Email {
				t.Fatalf("before the change: %q", got)
			}
			if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
				_, err := tx.ExecContext(context.Background(), change, u.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got := mail.Maintainer(context.Background(), a.Store.Read(), ""); got != "" {
				t.Errorf("after it: %q", got)
			}
		})
	}
}
