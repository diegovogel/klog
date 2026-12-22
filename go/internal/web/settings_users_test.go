package web_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

const (
	invitePath    = "/settings/users/invite"
	inviteFixed   = "Could not send the invitation. Check the mail configuration and try again."
	resendRefusal = "Reactivate the user before resending their invite."
)

func userPath(u store.User, action string) string {
	return fmt.Sprintf("/settings/users/%d/%s", u.ID, action)
}

// adminClient is an admin and a client signed in as them.
func adminClient(t *testing.T, a *testkit.App, opts ...testkit.UserOption) (store.User, *testkit.Client) {
	t.Helper()
	u := a.CreateUser(t, "ada@example.test", store.RoleAdmin, opts...)
	cl := a.Client(t)
	cl.ActingAs(u)
	return u, cl
}

func newInvite(name, email string, role store.UserRole) url.Values {
	return url.Values{"name": {name}, "email": {email}, "role": {string(role)}}
}

// pageError is the first message of key in the bag the last answer flashed.
func pageError(cl *testkit.Client, bag, key string) string {
	if got := cl.Session().Errors(bag).Get(key); len(got) > 0 {
		return got[0]
	}
	return ""
}

func invite(t *testing.T, a *testkit.App, userID int64) (store.UserInvite, bool) {
	t.Helper()
	inv, ok, err := store.InviteByUser(context.Background(), a.Store.Read(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		a.Sensitive(inv.Token)
	}
	return inv, ok
}

func userByEmail(t *testing.T, a *testkit.App, email string) (store.User, bool) {
	t.Helper()
	u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), email)
	if err != nil {
		t.Fatal(err)
	}
	return u, ok
}

func TestUserManagement_Invite_CreatesAUserAnInviteAndSendsTheMail(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Post(invitePath, newInvite("Newbie", "newbie@example.com", store.RoleMember)).RedirectsTo(settingsPage)

	u, ok := userByEmail(t, a, "newbie@example.com")
	if !ok || u.Role != store.RoleMember {
		t.Fatalf("user %v, role %q", ok, u.Role)
	}
	inv, ok := invite(t, a, u.ID)
	if !ok || inv.AcceptedAt.Valid || inv.ExpiresAt <= store.FormatTime(a.Clock().Now()) {
		t.Errorf("no usable invite (found %v)", ok)
	}
	sent := a.Mail().To("newbie@example.com")
	if len(sent) != 1 || !strings.Contains(sent[0].HTML, "http://localhost/invites/"+inv.Token) {
		t.Errorf("%d mails to the invitee", len(sent))
	}
	cl.Get(settingsPage).Status(200).Contains("Invitation sent.")
}

func TestUserManagement_Invite_RejectsDuplicateEmail(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	a.CreateUser(t, "dup@example.com", store.RoleMember)
	cl.Post(invitePath, newInvite("Dup", "dup@example.com", store.RoleMember)).SessionHasErrors("invite", "email")
	if n := len(a.Mail().Sent()); n != 0 {
		t.Errorf("%d mails", n)
	}
}

func TestUserManagement_Invite_RefusesAnAddressThatDiffersFromAUserSOnlyInLetterCase(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	a.CreateUser(t, "dup@example.com", store.RoleMember)
	cl.Post(invitePath, newInvite("Dup", "Dup@Example.COM", store.RoleMember)).SessionHasErrors("invite", "email")
	if msg := pageError(cl, "invite", "email"); msg != "The email has already been taken." {
		t.Errorf("message %q", msg)
	}
	if _, ok := userByEmail(t, a, "Dup@Example.COM"); ok || len(a.Mail().Sent()) != 0 {
		t.Error("a second account or a mail for one mailbox")
	}
}

func TestUserManagement_Invite_ForbidsNonAdmins(t *testing.T) {
	a := testkit.New(t)
	_, cl := settingsClient(t, a)
	cl.Post(invitePath, newInvite("X", "x@example.com", store.RoleMember)).Status(403)
	if _, ok := userByEmail(t, a, "x@example.com"); ok || len(a.Mail().Sent()) != 0 {
		t.Error("a member invited someone")
	}
}

// D50: the link is on KLOG_URL, whatever host the request names.
func TestSettings_InviteLinkIgnoresTheHost(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Host = "elsewhere.example"
	cl.Post(invitePath, newInvite("Newbie", "newbie@example.com", store.RoleMember))
	u, ok := userByEmail(t, a, "newbie@example.com")
	if !ok {
		t.Fatal("no invite was made")
	}
	invite(t, a, u.ID)
	sent := a.Mail().To("newbie@example.com")
	if len(sent) != 1 || strings.Contains(sent[0].HTML, "elsewhere.example") ||
		!strings.Contains(sent[0].HTML, "http://localhost/invites/") {
		t.Error("the link followed the request's host")
	}
}

func TestUserManagement_ResendInvite_ReplacesTheExistingTokenAndReSends(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "new@example.com", store.RoleMember)
	old := a.CreateInvite(t, u.ID)
	cl.Post(userPath(u, "resend-invite"), nil).RedirectsTo(settingsPage)
	got, ok := invite(t, a, u.ID)
	if !ok || got.Token == old.Token {
		t.Errorf("the token was not replaced (found %v)", ok)
	}
	if n := len(a.Mail().To("new@example.com")); n != 1 {
		t.Errorf("%d mails", n)
	}
	cl.Get(settingsPage).Status(200).Contains("Invitation resent.")
}

func TestUserManagement_ResendInvite_BlocksResendingAfterAcceptance(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "new@example.com", store.RoleMember)
	a.CreateInvite(t, u.ID, testkit.InviteAccepted())
	cl.Post(userPath(u, "resend-invite"), nil).SessionHasErrors("default", "invite")
	if len(a.Mail().Sent()) != 0 {
		t.Error("a mail was sent")
	}
}

func TestResendInviteFailure_ResendingAnInviteWhenTheMailFails_ShowsTheFixedTextReportsTheFailureAndHidesItsMessage(t *testing.T) {
	for name, fail := range map[string]func(t *testing.T, a *testkit.App){
		"a mail transport failure": func(_ *testing.T, a *testkit.App) {
			a.Mail().FailNext(&net.OpError{Op: "dial", Err: errors.New("smtp at 10.0.0.5 refused AUTH")})
		},
		// The mail goes out and storing the new token fails.
		"a failure that is not the mail's": func(t *testing.T, a *testkit.App) {
			refuseWrites(t, a, "DELETE ON user_invites", "outage at 10.0.0.5")
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := testkit.New(t)
			_, cl := adminClient(t, a)
			u := a.CreateUser(t, "new@example.com", store.RoleMember)
			old := a.CreateInvite(t, u.ID)
			fail(t, a)
			cl.Post(userPath(u, "resend-invite"), nil).RedirectsTo(settingsPage)
			if got := pageError(cl, "default", "invite"); got != inviteFixed {
				t.Errorf("error %q", got)
			}
			if !strings.Contains(a.Logs(), "10.0.0.5") {
				t.Error("the failure is not logged")
			}
			page := cl.Get(settingsPage).Status(200).Contains(inviteFixed).Text()
			if strings.Contains(page, "10.0.0.5") {
				t.Error("the page shows the failure's message")
			}
			if got, ok := invite(t, a, u.ID); !ok || got.Token != old.Token {
				t.Error("the old invite did not survive")
			}
		})
	}
}

func TestResendInviteFailure_ResendingAnInviteWhenTheMailFails_StillShowsTheRefusal(t *testing.T) {
	for _, c := range []struct {
		name, message string
		invitee       func(t *testing.T, a *testkit.App) store.User
	}{
		{"for a deactivated user", resendRefusal, func(t *testing.T, a *testkit.App) store.User {
			u := a.CreateUser(t, "new@example.com", store.RoleMember, testkit.Deactivated())
			a.CreateInvite(t, u.ID)
			return u
		}},
		{"for a user who was never invited", "This user was not invited; cannot resend an invite.", func(t *testing.T, a *testkit.App) store.User {
			return a.CreateUser(t, "new@example.com", store.RoleMember)
		}},
		{"for an invite already accepted", "User has already accepted their invite.", func(t *testing.T, a *testkit.App) store.User {
			u := a.CreateUser(t, "new@example.com", store.RoleMember)
			a.CreateInvite(t, u.ID, testkit.InviteAccepted())
			return u
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			_, cl := adminClient(t, a)
			cl.Post(userPath(c.invitee(t, a), "resend-invite"), nil)
			if got := pageError(cl, "default", "invite"); got != c.message {
				t.Errorf("error %q", got)
			}
			if len(a.Mail().Sent()) != 0 {
				t.Error("a mail was sent")
			}
		})
	}
}

func TestInviteHandlesMailFailure_RedirectsWithAnErrorWhenTheInviteServiceThrowsEGMailOutage(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	a.Mail().FailNext(errors.New("SMTP outage"))
	cl.Post(invitePath, newInvite("Newbie", "newbie@example.com", store.RoleMember), "Referer", "http://localhost/settings").
		RedirectsTo(settingsPage)
	if got := pageError(cl, "default", "invite"); got != inviteFixed {
		t.Errorf("error %q", got)
	}
	if !strings.Contains(a.Logs(), "SMTP outage") {
		t.Error("the failure is not logged")
	}
	if _, ok := userByEmail(t, a, "newbie@example.com"); ok {
		t.Error("the invited user stayed behind")
	}
}

// trigger adds a rival row inside the invite's own Write, after its rules
// ran, as a second request would have between the two.
func trigger(t *testing.T, a *testkit.App, sql string) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), sql)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUserManagement_Invite_AnswersASecondIdenticalInviteWithTheAddressMessageNotAMailFailure(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	trigger(t, a, `CREATE TRIGGER rival BEFORE INSERT ON users BEGIN
		INSERT INTO users (name, email, password) VALUES ('First', NEW.email, 'x'); END`)

	cl.Post(invitePath, newInvite("Twice", "twice@example.com", store.RoleMember), "Referer", "http://localhost/settings").
		RedirectsTo(settingsPage)
	if got := pageError(cl, "invite", "email"); got != "The email has already been taken." {
		t.Errorf("email error %q", got)
	}
	if got := pageError(cl, "default", "invite"); got != "" {
		t.Errorf("invite error %q", got)
	}
	if len(a.Mail().Sent()) != 0 {
		t.Error("a mail was sent")
	}
	if strings.Contains(a.Logs(), "Sending an invitation failed") {
		t.Errorf("a failure was logged:\n%s", a.Logs())
	}
	cl.Get(settingsPage).Status(200).Contains(`value="twice@example.com"`)
}

func TestUserManagement_Invite_StillReportsAnotherUniqueViolationAsAFailedInvite(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	trigger(t, a, fmt.Sprintf(`CREATE TRIGGER rival BEFORE INSERT ON user_invites BEGIN
		INSERT INTO user_invites (user_id, token, expires_at) VALUES (%d, NEW.token, '2100-01-01 00:00:00'); END`, admin.ID))

	cl.Post(invitePath, newInvite("Newbie", "newbie@example.com", store.RoleMember))
	if got := pageError(cl, "default", "invite"); got != inviteFixed {
		t.Errorf("invite error %q", got)
	}
	if !strings.Contains(a.Logs(), "user_invites.token") {
		t.Error("the failure is not logged")
	}
	if _, ok := userByEmail(t, a, "newbie@example.com"); ok {
		t.Error("the invited user stayed behind")
	}
}

func TestUserManagement_UsersTable_NamesEachRoleSelectAfterItsUser(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a, testkit.Name("Ada Admin"))
	a.CreateUser(t, "mo@example.test", store.RoleMember, testkit.Name("Mo Member"))

	cl.Get(settingsPage).Status(200).
		Contains(`aria-label="Role for Mo Member"`).
		Contains(`aria-label="Role for Ada Admin"`)
}

func TestInviteResendBlocking_BlocksResendingAnInviteWhenTheUserHasBeenDeactivated(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "gone@example.com", store.RoleMember, testkit.Deactivated())
	a.CreateInvite(t, u.ID)
	cl.Post(userPath(u, "resend-invite"), nil).RedirectsTo(settingsPage)
	if len(a.Mail().Sent()) != 0 {
		t.Error("a mail was sent")
	}
	cl.Get(settingsPage).Status(200).Contains("Reactivate the user before resending their invite")
}

func TestInviteResendRequiresInvite_TheRouteAlsoRejectsResendForAnUninvitedUser(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "new@example.com", store.RoleMember)
	cl.Post(userPath(u, "resend-invite"), nil).RedirectsTo(settingsPage).SessionHasErrors("default", "invite")
	if _, ok := invite(t, a, u.ID); ok || len(a.Mail().Sent()) != 0 {
		t.Error("an invite was made or sent")
	}
}

func roleForm(role store.UserRole) url.Values { return url.Values{"role": {string(role)}} }

func TestUserManagement_RoleUpdates_BlocksSelfDemotion(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	// A second admin, so only the self guard can refuse.
	a.CreateUser(t, "other@example.com", store.RoleAdmin)
	cl.Patch(userPath(admin, "role"), roleForm(store.RoleMember)).SessionHasErrors("default", "role")
	if a.User(t, admin.ID).Role != store.RoleAdmin {
		t.Error("the admin demoted themselves")
	}
}

func TestUserManagement_RoleUpdates_BlocksDemotingTheLastAdmin(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	a.CreateUser(t, "member@example.com", store.RoleMember)
	other := a.CreateUser(t, "other@example.com", store.RoleAdmin)
	cl.Patch(userPath(other, "role"), roleForm(store.RoleMember)).RedirectsTo(settingsPage).SessionHasNoErrors("default")
	if a.User(t, other.ID).Role != store.RoleMember {
		t.Fatal("the other admin was not demoted")
	}
	cl.Patch(userPath(admin, "role"), roleForm(store.RoleMember)).SessionHasErrors("default", "role")
	if a.User(t, admin.ID).Role != store.RoleAdmin {
		t.Error("the last admin was demoted")
	}
}

func TestUserManagement_RoleUpdates_PromotesAMemberToAdmin(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "member@example.com", store.RoleMember)
	cl.Patch(userPath(u, "role"), roleForm(store.RoleAdmin)).RedirectsTo(settingsPage)
	if a.User(t, u.ID).Role != store.RoleAdmin {
		t.Error("not promoted")
	}
	cl.Get(settingsPage).Status(200).Contains("Role updated.")
}

func TestRoleChangeOnDeactivatedAdmin_AllowsDemotingADeactivatedAdminEvenWhenOnlyOneActiveAdminRemains(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "gone@example.com", store.RoleAdmin, testkit.Deactivated())
	cl.Patch(userPath(u, "role"), roleForm(store.RoleMember)).RedirectsTo(settingsPage).SessionHasNoErrors("default")
	if a.User(t, u.ID).Role != store.RoleMember {
		t.Error("not demoted")
	}
}

func TestRoleChangeOnDeactivatedAdmin_StillBlocksDemotingTheLastActiveAdmin(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	other := a.CreateUser(t, "other@example.com", store.RoleAdmin)
	cl.Patch(userPath(other, "role"), roleForm(store.RoleMember)).RedirectsTo(settingsPage)
	if a.User(t, other.ID).Role != store.RoleMember {
		t.Fatal("the other admin was not demoted")
	}
	cl.Patch(userPath(admin, "role"), roleForm(store.RoleMember)).SessionHasErrors("default", "role")
	if a.User(t, admin.ID).Role != store.RoleAdmin {
		t.Error("the last active admin was demoted")
	}
}

func TestUserManagement_DeactivateReactivate_BlocksSelfDeactivation(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	a.CreateUser(t, "other@example.com", store.RoleAdmin)
	cl.Post(userPath(admin, "deactivate"), nil).SessionHasErrors("default", "deactivate")
	if a.User(t, admin.ID).DeactivatedAt.Valid {
		t.Error("the admin deactivated themselves")
	}
}

func TestUserManagement_DeactivateReactivate_BlocksDeactivatingTheLastAdmin(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	for _, email := range []string{"other@example.com", "second@example.com"} {
		u := a.CreateUser(t, email, store.RoleAdmin)
		cl.Post(userPath(u, "deactivate"), nil).RedirectsTo(settingsPage).SessionHasNoErrors("default")
		if !a.User(t, u.ID).DeactivatedAt.Valid {
			t.Fatalf("%s was not deactivated", email)
		}
	}
	cl.Post(userPath(admin, "deactivate"), nil).SessionHasErrors("default", "deactivate")
	if a.User(t, admin.ID).DeactivatedAt.Valid {
		t.Error("the last admin was deactivated")
	}
}

func TestUserManagement_DeactivateReactivate_ClearsRememberedDevicesWhenDeactivating(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "member@example.com", store.RoleMember,
		testkit.RememberedDevice("a", a.Clock().Now().Add(10*24*time.Hour)))
	cl.Post(userPath(u, "deactivate"), nil).RedirectsTo(settingsPage)
	if !a.User(t, u.ID).DeactivatedAt.Valid || len(deviceRows(t, a, u.ID)) != 0 {
		t.Error("still active, or a device is left")
	}
	cl.Get(settingsPage).Status(200).Contains("User deactivated.")
}

func TestUserManagement_DeactivateReactivate_ReactivatesAUser(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "member@example.com", store.RoleMember, testkit.Deactivated())
	cl.Post(userPath(u, "reactivate"), nil).RedirectsTo(settingsPage)
	if a.User(t, u.ID).DeactivatedAt.Valid {
		t.Error("still deactivated")
	}
	cl.Get(settingsPage).Status(200).Contains("User reactivated.")
}

var inviteRoleSelect = regexp.MustCompile(`(?s)<select id="invite-role"[^>]*>(.*?)</select>`)

func inviteRoleOptions(t *testing.T, cl *testkit.Client) string {
	t.Helper()
	m := inviteRoleSelect.FindStringSubmatch(cl.Get(settingsPage).Status(200).Text())
	if m == nil {
		t.Fatal("no role select on the page")
	}
	return m[1]
}

func TestInviteFormDefaultRole_PreselectsTheMemberRoleOnAFreshInviteForm(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	got := inviteRoleOptions(t, cl)
	if !strings.Contains(got, `<option value="member" selected>`) || strings.Contains(got, `<option value="admin" selected>`) {
		t.Errorf("options %q", got)
	}
}

func TestInviteFormDefaultRole_PreservesTheSubmittedRoleOnValidationFailure(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	cl.Post(invitePath, newInvite("X", "taken@example.com", store.RoleAdmin), "Referer", "http://localhost/settings")
	if got := inviteRoleOptions(t, cl); !strings.Contains(got, `<option value="admin" selected>`) {
		t.Errorf("options %q", got)
	}
}

func TestSettingsErrorRendering_ShowsAdminUserManagementErrorsOnTheSettingsPage(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "new@example.com", store.RoleMember)
	a.CreateInvite(t, u.ID, testkit.InviteAccepted())
	cl.Post(userPath(u, "resend-invite"), nil)
	cl.Get(settingsPage).Status(200).Contains("User has already accepted their invite")
}

func TestSettingsErrorRendering_ShowsTheLastAdminDemotionError(t *testing.T) {
	a := testkit.New(t)
	admin, cl := adminClient(t, a)
	cl.Patch(userPath(admin, "role"), roleForm(store.RoleMember))
	cl.Get(settingsPage).Status(200).Contains("You cannot demote yourself")
}

func TestFormErrorIsolation_DoesNotLeakTheInviteFormErrorsIntoTheAccountForm(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a, testkit.Name("Real Name"))
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	cl.Post(invitePath, newInvite("Spy", "taken@example.com", store.RoleMember), "Referer", "http://localhost/settings").
		RedirectsTo(settingsPage)
	cl.Get(settingsPage).Status(200).Contains("has already been taken").
		Contains(`value="Real Name"`).Contains(`value="ada@example.test"`)
}

var inviteNameLeak = regexp.MustCompile(`<input id="invite-name"[^>]*value="Pretender"`)

func TestFormErrorIsolation_DoesNotLeakTheAccountFormErrorsIntoTheInviteForm(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	cl.Patch(accountPath, url.Values{"name": {"Pretender"}, "email": {"newish@example.com"}},
		"Referer", "http://localhost/settings").RedirectsTo(settingsPage)
	page := cl.Get(settingsPage).Status(200).Contains(`value="Pretender"`).Contains(`id="invite-name"`).Text()
	if inviteNameLeak.MatchString(page) {
		t.Error("the invite form took the account form's name")
	}
}

// inviteServer is a server whose requests run on a context the test ends, as
// a browser that goes away ends one.
func inviteServer(t *testing.T, a *testkit.App) (*web.Server, *testkit.Client, func()) {
	t.Helper()
	srv, err := web.New(a.Deps(t))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var leave context.CancelFunc
	cl := testkit.NewClient(t, a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		mu.Lock()
		leave = cancel
		mu.Unlock()
		srv.ServeHTTP(w, r.WithContext(ctx))
	}))
	cl.ActingAs(a.CreateUser(t, "ada@example.test", store.RoleAdmin))
	return srv, cl, func() {
		mu.Lock()
		defer mu.Unlock()
		leave()
	}
}

// A browser that goes away during the send leaves the invite whole: the
// mailed link is the stored one.
func TestSettings_InviteOutlivesTheBrowser(t *testing.T) {
	a := testkit.New(t)
	_, cl, leave := inviteServer(t, a)
	a.Mail().OnSendContext(func(ctx context.Context, _ mail.Message) error {
		leave()
		return ctx.Err()
	})
	check := func(sent int) {
		t.Helper()
		u, ok := userByEmail(t, a, "new@example.test")
		if !ok {
			t.Fatal("no invited user")
		}
		inv, ok := invite(t, a, u.ID)
		if got := a.Mail().To(u.Email); !ok || len(got) != sent || !strings.Contains(got[sent-1].HTML, inv.Token) {
			t.Errorf("%d mails, the last without the stored token", len(got))
		}
	}
	cl.Post(invitePath, newInvite("Newbie", "new@example.test", store.RoleMember))
	check(1)
	u, _ := userByEmail(t, a, "new@example.test")
	cl.Post(userPath(u, "resend-invite"), nil)
	check(2)
}

// A server that stops waiting cancels a send that still hangs, and the invite
// is undone before the process exits.
func TestSettings_ShutdownEndsAHungInvite(t *testing.T) {
	a := testkit.New(t)
	srv, cl, _ := inviteServer(t, a)
	a.Mail().OnSendContext(func(ctx context.Context, m mail.Message) error {
		if mail.IsErrorOccurred(m, a.Config.AppName) {
			return nil
		}
		cut, cancel := context.WithCancel(context.Background())
		cancel()
		_ = srv.Shutdown(cut)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
			t.Error("the send was not cancelled")
			return nil
		}
	})
	cl.Post(invitePath, newInvite("Newbie", "new@example.test", store.RoleMember))
	if _, ok := userByEmail(t, a, "new@example.test"); ok {
		t.Error("the invited user stayed behind")
	}
}

// PHP's SQLite finds no id in a key with a NUL byte; the one linked here
// reads what comes before it.
func TestSettings_ANULByteInAUserIDNamesNobody(t *testing.T) {
	a := testkit.New(t)
	_, cl := adminClient(t, a)
	u := a.CreateUser(t, "new@example.com", store.RoleMember)
	for _, action := range []string{"deactivate", "reactivate", "resend-invite"} {
		cl.Post(fmt.Sprintf("/settings/users/%d%%00/%s", u.ID, action), nil).Status(404)
	}
	if got := a.User(t, u.ID); got != u {
		t.Error("the user was changed")
	}
}
