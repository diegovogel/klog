package web_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The helpers of the invite tests are prefixed "invite".

// inviteCreate is UserInviteFactory::for($user)->create(): an unaccepted
// invite expiring in two days, with a token made of c.
func inviteCreate(t *testing.T, a *testkit.App, u store.User, c byte) store.UserInvite {
	t.Helper()
	return inviteCreateExpiring(t, a, u, c, a.Clock().Now().Add(48*time.Hour))
}

func inviteCreateExpiring(t *testing.T, a *testkit.App, u store.User, c byte, expires time.Time) store.UserInvite {
	t.Helper()
	token := strings.Repeat(string(c), 64)
	a.Sensitive(token)
	var inv store.UserInvite
	err := a.Store.Write(context.Background(), func(tx *store.Tx) (err error) {
		inv, err = store.InsertInvite(tx.Context(), tx, u.ID, token, expires, a.Clock().Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// inviteAccepted is the factory's accepted() state, or $invite->update(
// ['accepted_at' => now()]).
func inviteAccepted(t *testing.T, a *testkit.App, inv store.UserInvite) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.ClaimInvite(tx.Context(), tx, inv.ID, a.Clock().Now())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// inviteForm is a valid accept body.
func inviteForm(name string) url.Values {
	return url.Values{"name": {name}, "password": {"super-secret-12"}, "password_confirmation": {"super-secret-12"}}
}

func TestInviteController_Show_RendersTheFormForAUsableInvite(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreate(t, a, u, 'a')
	a.Client(t).Get("/invites/" + inv.Token).Status(200).Contains("invited@example.test").
		Contains(`action="/invites/` + inv.Token + `"`)
}

func TestInviteController_Show_404sForAnExpiredInvite(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreateExpiring(t, a, u, 'b', a.Clock().Now().Add(-24*time.Hour))
	a.Client(t).Get("/invites/" + inv.Token).Status(404)
}

func TestInviteController_Show_404sForAnAlreadyAcceptedInvite(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreate(t, a, u, 'c')
	inviteAccepted(t, a, inv)
	a.Client(t).Get("/invites/" + inv.Token).Status(404)
}

func TestInviteController_Show_404sForAnUnknownToken(t *testing.T) {
	a := testkit.New(t)
	a.Client(t).Get("/invites/nope").Status(404)
}

func TestInviteController_Accept_SetsPasswordMarksInviteAcceptedAndLogsTheUserIn(t *testing.T) {
	a := testkit.New(t)
	a.Sensitive("super-secret-12")
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreate(t, a, u, 'd')
	c := a.Client(t)

	c.Post("/invites/"+inv.Token, inviteForm("Renamed")).RedirectsTo("/")

	sess := c.Session()
	if sess.UserID != u.ID {
		t.Fatalf("signed in as %d, want %d", sess.UserID, u.ID)
	}
	if v, ok := sess.Get("success"); !ok || string(v) != `"Welcome to Klog."` {
		t.Errorf("success flash %s, %v", v, ok)
	}
	fresh := a.User(t, u.ID)
	if fresh.Name != "Renamed" {
		t.Errorf("name %q", fresh.Name)
	}
	if !a.Auth().CheckPassword(context.Background(), fresh, "super-secret-12") {
		t.Error("the new password does not match")
	}
	got, ok, err := store.InviteByUser(context.Background(), a.Store.Read(), u.ID)
	if err != nil || !ok || !got.AcceptedAt.Valid {
		t.Fatalf("invite %+v, %v, %v", got, ok, err)
	}
	if _, ok := c.Cookie("klog_remember"); ok {
		t.Error("the accept set a remember cookie")
	}
}

func TestInviteController_Accept_RendersAnEmptyNameFieldWhenTheOldNameIsAnArray(t *testing.T) {
	a := testkit.New(t)
	a.Sensitive("super-secret-12")
	u := a.CreateUser(t, "invited@example.test", store.RoleMember, testkit.Name("Invited Name"))
	inv := inviteCreate(t, a, u, 'e')
	page := "/invites/" + inv.Token
	c := a.Client(t)

	form := url.Values{"name[0]": {"a"}, "password": {"super-secret-12"}, "password_confirmation": {"super-secret-12"}}
	c.Post(page, form, "Referer", "http://localhost"+page).RedirectsTo(page)

	res := c.Get(page).Status(200).Contains("The name field must be a string.").Contains(`value=""`)
	if strings.Contains(res.Text(), "Invited Name") {
		t.Error("the page prints the stored name although an old name was flashed")
	}
}

func TestInviteController_Accept_RejectsAcceptForAnExpiredInvite(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreateExpiring(t, a, u, 'f', a.Clock().Now().Add(-24*time.Hour))
	a.Client(t).Post("/invites/"+inv.Token, inviteForm("X")).Status(404)
}

func TestDeactivationEnforcement_RejectsAcceptingAnInviteWhenTheUnderlyingUserHasBeenDeactivated(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "gone@example.test", store.RoleMember, testkit.Deactivated())
	inv := inviteCreate(t, a, u, 'g')
	c := a.Client(t)
	c.Get("/invites/" + inv.Token).Status(404)
	c.Post("/invites/"+inv.Token, inviteForm("X")).Status(404)
	if got := a.User(t, u.ID); got.Name != u.Name || got.Password != u.Password {
		t.Error("the refused accept changed the user")
	}
}

func TestInviteAcceptIsAtomic_Returns404FromTheControllerWhenAnInviteHasBeenConsumed(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreate(t, a, u, 'h')
	inviteAccepted(t, a, inv)
	a.Client(t).Post("/invites/"+inv.Token, inviteForm("X")).Status(404)
	if got := a.User(t, u.ID); got.Name != u.Name || got.Password != u.Password {
		t.Error("the refused accept changed the user")
	}
}

// TestInvite_AcceptValidatesBeforeToken: AcceptInviteRequest resolves
// before the controller looks the token up, so an invalid body for a dead
// token goes back with its errors instead of a 404.
func TestInvite_AcceptValidatesBeforeToken(t *testing.T) {
	a := testkit.New(t)
	c := a.Client(t)
	c.Post("/invites/nope", url.Values{"name": {""}, "password": {"short"}, "password_confirmation": {"other"}},
		"Referer", "http://localhost/invites/nope").
		RedirectsTo("/invites/nope").
		SessionHasErrors("default", "name", "password")
}

// TestInvite_SignedInUserSentHome: the invite routes are guest routes, so
// a signed-in user is sent to / without the invite being looked at or
// spent.
func TestInvite_SignedInUserSentHome(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreate(t, a, u, 'i')
	c := a.Client(t).ActingAs(a.CreateUser(t, "member@example.test", store.RoleMember))
	c.Get("/invites/" + inv.Token).RedirectsTo("/")
	c.Post("/invites/"+inv.Token, inviteForm("X")).RedirectsTo("/")
	if got, _, _ := store.InviteByUser(context.Background(), a.Store.Read(), u.ID); got.AcceptedAt.Valid {
		t.Error("a signed-in user's post spent the invite")
	}
}

// inviteClaimingHasher is bcrypt that runs onHash first: the accept hashes
// the new password between the token lookup and its Write, so a hook here
// lands in that window.
type inviteClaimingHasher struct {
	auth.Bcrypt
	onHash func()
}

func (h inviteClaimingHasher) Hash(pw []byte, cost int) (string, error) {
	h.onHash()
	return h.Bcrypt.Hash(pw, cost)
}

// TestInvite_AcceptRacedClaimIs404: an accept that passed the token lookup
// but lost the claim to another accept is a 404 (PHP's catch of
// InviteAlreadyConsumedException), signs nobody in and leaves the winner's
// user row alone.
func TestInvite_AcceptRacedClaimIs404(t *testing.T) {
	var a *testkit.App
	var inv store.UserInvite
	a = testkit.New(t, testkit.WithHasher(inviteClaimingHasher{onHash: func() { inviteAccepted(t, a, inv) }}))
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv = inviteCreate(t, a, u, 'j')
	c := a.Client(t)
	c.Post("/invites/"+inv.Token, inviteForm("X")).Status(404)
	if got := a.User(t, u.ID); got.Name != u.Name || got.Password != u.Password {
		t.Error("the accept that lost the claim changed the user")
	}
	if sess := c.Session(); sess.UserID != 0 {
		t.Errorf("signed in as %d after losing the claim", sess.UserID)
	}
}

// TestInvite_AcceptRotatesSessionAndToken: the accept signs in on a new
// session id with a new CSRF token (Auth::login and regenerate), so a
// session id or token planted before the accept is worthless after it.
func TestInvite_AcceptRotatesSessionAndToken(t *testing.T) {
	a := testkit.New(t)
	a.Sensitive("super-secret-12")
	u := a.CreateUser(t, "invited@example.test", store.RoleMember)
	inv := inviteCreate(t, a, u, 'k')
	c := a.Client(t)
	c.Get("/invites/" + inv.Token).Status(200)
	oldID, _ := c.Cookie(session.CookieName)
	oldToken := c.Token()

	c.Post("/invites/"+inv.Token, inviteForm("Renamed")).RedirectsTo("/")

	newID, _ := c.Cookie(session.CookieName)
	if newID == "" || newID == oldID {
		t.Fatal("the accept kept the session id")
	}
	if sess := c.Session(); sess.UserID != u.ID || sess.Token() == oldToken {
		t.Fatalf("signed in as %d, token rotated %v", sess.UserID, sess.Token() != oldToken)
	}
	planted := a.Client(t)
	planted.SetCookie(session.CookieName, oldID)
	if sess := planted.Session(); sess.UserID != 0 {
		t.Fatalf("the pre-accept session id is signed in as %d", sess.UserID)
	}
}
