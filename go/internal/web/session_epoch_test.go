package web_test

import (
	"context"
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

// The stand-in for GET / is /probe.
func TestSessionEpoch_Login_StoresTheEpochOfTheRowARememberCookieAuthenticated(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.RememberToken("recaller-token"))
	revokeVia(t, a, u.ID)
	revokeVia(t, a, u.ID)
	cl, _ := rememberClient(t, a, u)
	cl.Get("/probe").Status(200)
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

	cl := probeClient(t, a)
	loginPost(cl, u.Email, "secret123").RedirectsTo("/")
	if s, row := cl.Session(), a.User(t, u.ID); s.AuthEpoch != 0 || row.SessionEpoch != 1 {
		t.Fatalf("session epoch %d, row epoch %d", s.AuthEpoch, row.SessionEpoch)
	}
	cl.Get("/probe").RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
}

func TestSessionEpoch_Revocation_KillsEverySessionOfADeactivatedUserEvenOneCreatedInTheSameSecond(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	cl := probeClient(t, a)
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
	cl.Get("/probe").RedirectsTo("/login")
	loginSignedInAs(t, cl, 0)
}
