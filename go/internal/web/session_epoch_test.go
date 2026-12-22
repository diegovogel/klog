package web_test

import (
	"context"
	"net/url"
	"sync"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// loginEpochHasher is bcrypt with a hook after each comparison, which lands
// between the password check and the login's Write.
type loginEpochHasher struct {
	auth.Bcrypt
	afterCompare func()
}

func (h *loginEpochHasher) Compare(hash string, pw []byte) bool {
	ok := h.Bcrypt.Compare(hash, pw)
	if h.afterCompare != nil {
		h.afterCompare()
	}
	return ok
}

func TestSessionEpoch_Login_StoresTheEpochOfTheRowItAuthenticated(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	revokeVia(t, a, u.ID)
	revokeVia(t, a, u.ID)
	cl := a.Client(t)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	if got := cl.Session().AuthEpoch; got != 2 {
		t.Errorf("auth epoch %d, want 2", got)
	}
}

func TestSessionEpoch_Login_StoresTheEpochOfTheRowARememberCookieAuthenticated(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	revokeVia(t, a, u.ID)
	revokeVia(t, a, u.ID)
	cl, _ := rememberClient(t, a, u)
	cl.Get("/").Status(200)
	if s := cl.Session(); s.UserID != u.ID || s.AuthEpoch != 2 {
		t.Errorf("session user %d at epoch %d, want %d at 2", s.UserID, s.AuthEpoch, u.ID)
	}
}

func TestSessionEpoch_Login_KeepsTheCheckedRowEpochWhenARevocationRacesTheLoginSoTheSessionDiesAtItsNextRequest(t *testing.T) {
	h := &loginEpochHasher{}
	a := testkit.New(t, testkit.WithHasher(h))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	// The revocation commits after the password was checked and before the
	// login stores the epoch.
	var once sync.Once
	h.afterCompare = func() { once.Do(func() { revokeVia(t, a, u.ID) }) }

	cl := client(t, a)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	if s, row := cl.Session(), a.User(t, u.ID); s.AuthEpoch != 0 || row.SessionEpoch != 1 {
		t.Fatalf("session epoch %d, row epoch %d", s.AuthEpoch, row.SessionEpoch)
	}
	cl.Get("/").RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
}

func TestSessionEpoch_Revocation_KillsEverySessionOfADeactivatedUserEvenOneCreatedInTheSameSecond(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	cl := client(t, a)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	signedIn := cl.Session()
	ctx := context.Background()
	if err := a.Auth().Deactivate(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Auth().Reactivate(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	reactivated := a.User(t, u.ID)
	if reactivated.SessionEpoch != 1 {
		t.Fatalf("epoch %d, want 1", reactivated.SessionEpoch)
	}
	// Go also deletes the user's sessions rows, which alone would end this
	// one; the epoch must end it too, as PHP's test (array sessions, no
	// rows to delete) shows: a session signed in before the deactivation
	// is stale for the reactivated user.
	if !auth.Stale(signedIn, reactivated) {
		t.Error("a session signed in before the deactivation is not stale after the reactivation")
	}
	cl.Get("/").RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
}

// devices signs the same user in on two clients through the login form.
func devices(t *testing.T, a *testkit.App, extra ...string) (store.User, *testkit.Client, *testkit.Client) {
	t.Helper()
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("old-pass-123"))
	other, acting := client(t, a), client(t, a)
	loginPost(other, u.Email, "old-pass-123", extra...).RedirectsTo("/")
	loginPost(acting, u.Email, "old-pass-123", extra...).RedirectsTo("/")
	return a.User(t, u.ID), other, acting
}

func changePassword(acting *testkit.Client) {
	acting.Patch(passwordPath, passwordForm("old-pass-123", "new-secret-1234")).RedirectsTo(settingsPage)
}

func logOutOthers(acting *testkit.Client) {
	acting.Post(logOutPath, url.Values{"password": {"old-pass-123"}}).RedirectsTo(settingsPage)
}

func TestSessionEpoch_Revocation_KillsASessionCreatedInTheSameSecondAsAnotherSessionRevokes(t *testing.T) {
	a := testkit.New(t)
	_, other, acting := devices(t, a)
	changePassword(acting)
	other.Get("/").RedirectsTo("/login")
	loginSignedInAs(t, other, 0)
}

func TestSessionEpoch_Revocation_KeepsTheActingSessionAliveAfterAPasswordChange(t *testing.T) {
	a := testkit.New(t)
	_, _, acting := devices(t, a)
	changePassword(acting)
	if got := acting.Session().AuthEpoch; got != 1 {
		t.Errorf("auth epoch %d, want 1", got)
	}
	acting.Get("/").Status(200)
}

func TestSessionEpoch_Revocation_KeepsTheActingSessionAliveAfterLoggingOutOtherDevicesAndKillsTheOthers(t *testing.T) {
	a := testkit.New(t)
	_, other, acting := devices(t, a)
	logOutOthers(acting)
	if got := acting.Session().AuthEpoch; got != 1 {
		t.Errorf("auth epoch %d, want 1", got)
	}
	acting.Get("/").Status(200)
	other.Get("/").RedirectsTo("/login")
}

// Go's remember cookie is bound to the password hash, so the acting device's
// is the one issued again, and the other device's kick must not cycle the
// token it is bound to.
func TestSessionEpoch_Revocation_KeepsTheActingDeviceRememberCookieWorkingAfterALoggedOutDeviceMakesARequest(t *testing.T) {
	a := testkit.New(t)
	u, other, acting := devices(t, a, "remember", "1")
	logOutOthers(acting)
	value, ok := acting.Cookie(auth.RememberCookie)
	if !ok {
		t.Fatal("no remember cookie")
	}
	a.Sensitive(value)
	other.Get("/").RedirectsTo("/login")
	later := client(t, a)
	later.SetCookie(auth.RememberCookie, value)
	later.Get("/").Status(200)
	loginSignedInAs(t, later, u.ID)
}
