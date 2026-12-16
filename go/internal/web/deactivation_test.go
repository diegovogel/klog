package web_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The stand-in for GET / is /probe.
func TestDeactivationEnforcement_LogsOutAnAlreadyAuthenticatedUserOnceTheyAreDeactivated(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("pass"))
	cl := probeClient(t, a)
	cl.ActingAs(u)
	cl.Get("/probe").Status(200)
	if err := a.Auth().Deactivate(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	cl.Get("/probe").RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
}

// A deactivation that leaves the session row (deactivated_at written
// directly) is caught by the user-active step itself.
func TestDeactivation_KicksASurvivingSession(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember)
	cl := probeClient(t, a)
	cl.ActingAs(u)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `UPDATE users SET deactivated_at = ? WHERE id = ?`, store.FormatTime(a.Clock().Now()), u.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cl.Get("/probe").RedirectsTo("/login")
	cl.Get("/login").Status(200).Contains("These credentials do not match our records.")
}

// The stand-in for GET / is /probe. The user's session_invalidated_at is
// the very second of the login: the epoch, not the timestamp, decides.
func TestSameSecondLoginAfterInvalidation_DoesNotKickAFreshLoginThatLandsInTheSameSecondAsAPriorInvalidation(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), `UPDATE users SET session_invalidated_at = ? WHERE id = ?`, store.FormatTime(a.Clock().Now()), u.ID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cl := probeClient(t, a)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	cl.Get("/probe").Status(200)
}
