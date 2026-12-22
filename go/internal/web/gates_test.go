package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/demo"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestGates_GuestGateSendsASignedInUserHome(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	cl.Get("/login").RedirectsTo("/")
	cl.Get("/invites/abc").RedirectsTo("/")
}

func TestGates_AuthGate(t *testing.T) {
	t.Run("a GET stores the intended URL and redirects to login", func(t *testing.T) {
		cl := testkit.New(t).Client(t)
		cl.Get("/search?q=a%20b&f=1").RedirectsTo("/login")
		if got := cl.Session().IntendedURL(); got != "/search?f=1&q=a%20b" {
			t.Errorf("intended %q", got)
		}
	})
	t.Run("a HEAD stores no intended URL", func(t *testing.T) {
		cl := testkit.New(t).Client(t)
		cl.Do(cl.Request(http.MethodHead, "/search", nil)).RedirectsTo("/login")
		if got := cl.Session().IntendedURL(); got != "/" {
			t.Errorf("intended %q, want the previous URL", got)
		}
	})
	t.Run("JSON gets 401", func(t *testing.T) {
		cl := testkit.New(t).Client(t)
		res := cl.Get("/search", "Accept", jsonAccept).Status(401)
		if res.Text() != `{"message":"Unauthenticated."}` {
			t.Errorf("body %s", res.Body)
		}
	})
	t.Run("a POST stores the previous URL", func(t *testing.T) {
		cl := testkit.New(t).Client(t)
		cl.Get("/login")
		cl.Post("/logout", nil).RedirectsTo("/login")
		if got := cl.Session().IntendedURL(); got != "/login" {
			t.Errorf("intended %q", got)
		}
	})
	t.Run("a session whose user is gone is a guest", func(t *testing.T) {
		a := testkit.New(t)
		cl := a.Client(t)
		u := a.CreateUser(t, "gone@example.test", store.RoleMember)
		cl.ActingAs(u)
		if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), "DELETE FROM users WHERE id = ?", u.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		cl.Get("/search").RedirectsTo("/login")
		cl.Get("/login").Status(200)
	})
}

func TestGates_AdminGateIs403ForAMember(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	cl.Get("/settings/screenshots/status", "Accept", jsonAccept).Status(403).Contains(`"message": ""`)
}

func TestGates_BindingMissIsTheModel404(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "admin@example.test", store.RoleAdmin))
	res := cl.Post("/settings/users/999/deactivate", nil, "Accept", jsonAccept).Status(404)
	expectMessage(t, res, `No query results for model [App\Models\User] 999`)
}

func TestGates_BlockInDemo(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	cl.Get("/offline")
	cl.Patch("/settings/account", url.Values{"name": {"x"}}, "Referer", "http://localhost/settings").RedirectsTo("/settings")
	raw, ok := cl.Session().Get("error")
	var msg string
	if ok {
		_ = json.Unmarshal(raw, &msg)
	}
	if msg != demo.BlockedMessage {
		t.Errorf("flash error %q", msg)
	}
	// Outside demo mode the row reaches its handler.
	b := testkit.New(t)
	cl2 := b.Client(t)
	cl2.ActingAs(b.CreateUser(t, "m@example.test", store.RoleMember))
	cl2.Patch("/settings/account", url.Values{"name": {"x"}}).SessionHasErrors("account", "email")
}

func TestDemoMode_DemoAbuseThrottling_CapsTheDemoLimitersInDemoMode(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	for i := 1; i <= demo.WritesPerMinute; i++ {
		res := cl.Post("/uploads/init", nil, "Accept", jsonAccept)
		if res.Code == 429 {
			t.Fatalf("throttled at %d", i)
		}
		if got := res.Header.Get("X-RateLimit-Remaining"); got != strconv.Itoa(demo.WritesPerMinute-i) {
			t.Fatalf("remaining %q at %d", got, i)
		}
	}
	res := cl.Post("/uploads/init", nil, "Accept", jsonAccept).Status(429)
	if res.Header.Get("Retry-After") != "60" || res.Header.Get("X-RateLimit-Limit") != "30" {
		t.Errorf("headers %v", res.Header)
	}
	a.Clock().Advance(61e9)
	if cl.Post("/uploads/init", nil, "Accept", jsonAccept).Code == 429 {
		t.Error("still throttled after the decay")
	}
	// Chunks have their own, larger limit. No such upload: the limiter
	// counts before the binding answers.
	for i := 1; i <= demo.ChunksPerMinute; i++ {
		res := cl.PostChunk(unknownChunk, "0", []byte("x"), "Accept", jsonAccept)
		if res.Code == 429 {
			t.Fatalf("chunks throttled at %d", i)
		}
		if got := res.Header.Get("X-RateLimit-Limit"); got != "300" {
			t.Fatalf("chunk limit %q", got)
		}
	}
	cl.PostChunk(unknownChunk, "0", []byte("x"), "Accept", jsonAccept).Status(429)
}

const unknownChunk = "/uploads/00000000-0000-7000-8000-000000000000/chunk"

func TestDemoMode_DemoAbuseThrottling_MakesTheDemoLimitersUnlimitedOutsideDemoMode(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	for name, res := range map[string]*testkit.Response{
		"demo-writes": cl.Post("/uploads/init", nil, "Accept", jsonAccept),
		"demo-chunks": cl.PostChunk(unknownChunk, "0", []byte("x"), "Accept", jsonAccept),
	} {
		if res.Header.Get("X-RateLimit-Limit") != "" {
			t.Errorf("the %s limiter runs outside demo mode", name)
		}
	}
}

func TestGates_UnnamedThrottlePerUser(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "m@example.test", store.RoleMember))
	for range 5 {
		if cl.Post("/two-factor/resend", nil).Code == 429 {
			t.Fatal("throttled early")
		}
	}
	cl.Post("/two-factor/resend", nil).Status(429)
}

func TestLogin_ShowsTheDemoLoginOnlyWhenTheAccountExists(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	cl := a.Client(t)
	if res := cl.Get("/login").Status(200); strings.Contains(res.Text(), "Enter demo") {
		t.Error("the demo login is offered before the account exists")
	}
	a.CreateUser(t, a.Config.Demo.Email, store.RoleMember)
	cl.Get("/login").Status(200).Contains("Enter demo").Contains(a.Config.Demo.Email)
}

func TestLogin_ValidInputReachesTheLoginAttempt(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Post("/login", url.Values{"email": {"a@example.test"}, "password": {"x"}}).RedirectsTo("/").SessionHasErrors("default", "email")
}

func TestLogin_FailedLoginFlashesOldInputWithoutThePassword(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Get("/login")
	cl.Post("/login", url.Values{"email": {"  nope  "}, "password": {"secret"}}).RedirectsTo("/login").SessionHasErrors("default", "email")
	old := cl.Session().OldInput()
	if v, _ := old.String("email"); v != "nope" {
		t.Errorf("old email %q", v)
	}
	if old.Has("password") || old.Has("_token") == false {
		t.Errorf("old input %v", old.Keys())
	}
	res := cl.Get("/login").Status(200)
	res.Contains(`value="nope"`)
}
