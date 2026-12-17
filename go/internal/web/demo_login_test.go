package web_test

import (
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestDemoMode_OneClickDemoLogin_404sWhenTheAppIsNotInDemoMode(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, a.Config.Demo.Email, store.RoleAdmin)
	cl := a.Client(t)
	cl.Post("/demo/login", nil).Status(404)
	loginSignedInAs(t, cl, 0)
}

func TestDemoMode_OneClickDemoLogin_LogsInAsTheDemoAccountAndRedirectsWhenInDemoMode(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	demo := a.CreateUser(t, a.Config.Demo.Email, store.RoleAdmin)
	cl := a.Client(t)
	res := cl.Post("/demo/login", nil).RedirectsTo("/")
	loginSignedInAs(t, cl, demo.ID)
	if _, ok := res.Cookie("klog_remember"); ok {
		t.Error("the demo login set a remember cookie")
	}
}

func TestDemoMode_OneClickDemoLogin_503sInDemoModeWhenTheDemoAccountIsMissing(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	cl := a.Client(t)
	// Laravel's 503 page does not print the abort message; JSON carries it.
	cl.Post("/demo/login", nil).Status(503).Contains("Service Unavailable")
	loginSignedInAs(t, cl, 0)
	var body struct{ Message string }
	cl.PostJSON("/demo/login", map[string]any{}).Status(503).JSON(&body)
	if body.Message != "Demo account is not available." {
		t.Errorf("message %q", body.Message)
	}
	if logs := a.Logs(); strings.Contains(logs, "Demo account is not available.") {
		t.Errorf("the 503 was reported: %s", logs)
	}
}

func TestDemoMode_OneClickDemoLogin_WillNotLogInADeactivatedDemoAccount(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	a.CreateUser(t, a.Config.Demo.Email, store.RoleAdmin, testkit.Deactivated())
	cl := a.Client(t)
	cl.Post("/demo/login", nil).Status(503)
	loginSignedInAs(t, cl, 0)
}

func TestDemoMode_OneClickDemoLogin_HidesTheOneClickPanelUntilTheDemoAccountExists(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	if res := a.Client(t).Get("/login").Status(200); strings.Contains(res.Text(), "Enter demo") {
		t.Error("the one-click panel is shown before the account exists")
	}
}

func TestDemoMode_OneClickDemoLogin_ShowsTheOneClickPanelOnceTheDemoAccountExists(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	a.CreateUser(t, a.Config.Demo.Email, store.RoleAdmin)
	a.Client(t).Get("/login").Status(200).Contains("Enter demo")
}

// redirect()->intended('/'), not a plain "/": a guest sent to /login from a
// Member page lands there after the one-click login.
func TestDemoLogin_RedirectsIntended(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	a.CreateUser(t, a.Config.Demo.Email, store.RoleAdmin)
	cl := client(t, a)
	// A query string keeps the intended URL apart from the "/" default.
	cl.Get("/?x=1").RedirectsTo("/login")
	cl.Post("/demo/login", nil).RedirectsTo("/?x=1")
	cl.Get("/?x=1").Status(200)
}
