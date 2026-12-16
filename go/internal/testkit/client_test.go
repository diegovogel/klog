package testkit_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func TestClient_KeepsTheSessionCookie(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Get("/login").Status(http.StatusOK)
	first, ok := cl.Cookie(session.CookieName)
	if !ok || first == "" {
		t.Fatal("no session cookie after GET /login")
	}
	token := cl.Token()
	if token == "" || cl.Token() != token {
		t.Error("the token changes between reads")
	}
	if v, _ := cl.Cookie(session.CookieName); v != first {
		t.Error("reading the token changed the session")
	}
}

func TestClient_PostAddsTheToken(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Post("/login", url.Values{"email": {"nobody"}}).RedirectsTo("/").SessionHasErrors("default", "email", "password")
	cl.Post("/login", url.Values{"_token": {"wrong"}}).Status(419)
}

func TestClient_ActingAs(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	u := a.CreateUser(t, "user@example.test", store.RoleMember)
	cl.ActingAs(u)
	if s := cl.Session(); s.UserID != u.ID || !s.TwoFactorOK {
		t.Errorf("session user %d (2FA %v), want %d", s.UserID, s.TwoFactorOK, u.ID)
	}
	cl.Get("/login").RedirectsTo("/")
}

func TestClient_PostJSONAndMultipart(t *testing.T) {
	cl := testkit.New(t).Client(t)
	res := cl.PostJSON("/login", map[string]string{"email": "nobody"}).Status(422)
	if !strings.Contains(res.Text(), `"errors":{"email"`) {
		t.Errorf("body %s", res.Body)
	}
	cl.PostMultipart("/login", testkit.Part{Name: "email", Body: []byte("nobody")},
		testkit.Part{Name: "f", Filename: "a.txt", Body: []byte("x")}).RedirectsTo("/").SessionHasErrors("default", "email")
}

// TestResponse_Cookie: a response's Set-Cookie for a name, with its
// attributes; none for a name it did not set.
func TestResponse_Cookie(t *testing.T) {
	cl := testkit.New(t).Client(t)
	res := cl.Get("/login")
	ck, ok := res.Cookie(session.CookieName)
	if v, _ := cl.Cookie(session.CookieName); !ok || ck.Value != v || !ck.HttpOnly || ck.MaxAge <= 0 {
		t.Fatalf("Cookie(%q) = %+v, %v", session.CookieName, ck, ok)
	}
	if ck, ok := res.Cookie("klog_remember"); ok {
		t.Errorf("a cookie the response did not set: %+v", ck)
	}
}
