package web_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestLoginDeactivatedUser_RejectsLoginForDeactivatedUsersWithGenericInvalidCredentials(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"), testkit.Deactivated())
	cl := a.Client(t)
	loginPost(cl, u.Email, "secret123").SessionHasErrors("default", "email")
	if got := cl.Session().Errors("default").First("email"); got != "These credentials do not match our records." {
		t.Errorf("email error %q", got)
	}
	loginSignedInAs(t, cl, 0)
}

func TestLoginDeactivatedUser_AcceptsLoginAgainAfterReactivation(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"), testkit.Deactivated())
	if err := a.Auth().Reactivate(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	cl := a.Client(t)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	loginSignedInAs(t, cl, u.ID)
}
