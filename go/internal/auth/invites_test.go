package auth_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The helpers of the invite tests are prefixed "invite".

// inviteURL is the accept link phase 9 will build from KLOG_URL alone, never
// from the request's Host (D50).
func inviteURL(token string) string { return "http://localhost/invites/" + token }

// inviteInsert is UserInviteFactory: an invite for the user with token,
// expiring at expires.
func inviteInsert(t *testing.T, a *testkit.App, userID int64, token string, expires time.Time) store.UserInvite {
	t.Helper()
	a.Sensitive(token)
	var inv store.UserInvite
	write(t, a, func(tx *store.Tx) (err error) {
		inv, err = store.InsertInvite(tx.Context(), tx, userID, token, expires, a.Clock().Now())
		return err
	})
	return inv
}

// inviteToken is a distinct 64-character token for a test invite.
func inviteToken(c byte) string { return strings.Repeat(string(c), 64) }

// inviteOf is the user's invite as stored now.
func inviteOf(t *testing.T, a *testkit.App, userID int64) (store.UserInvite, bool) {
	t.Helper()
	inv, ok, err := store.InviteByUser(context.Background(), a.Store.Read(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return inv, ok
}

// inviteCount counts rows of table matching where.
func inviteCount(t *testing.T, a *testkit.App, table, where string, args ...any) int {
	t.Helper()
	var n int
	q := "SELECT count(*) FROM " + table
	if where != "" {
		q += " WHERE " + where
	}
	if err := a.Store.Read().QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// inviteState is every users and user_invites row and the sqlite_sequence
// rows of both tables, as text.
func inviteState(t *testing.T, a *testkit.App) string {
	t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT id, name, email, password, role, created_at, updated_at FROM users ORDER BY id`,
		`SELECT id, user_id, token, expires_at, accepted_at FROM user_invites ORDER BY id`,
		`SELECT name, seq FROM sqlite_sequence WHERE name IN ('users', 'user_invites') ORDER BY name`,
	} {
		rows, err := a.Store.Read().QueryContext(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&b, vals...)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

// inviteMember is a plain member, as User::factory()->create().
func inviteMember(t *testing.T, a *testkit.App, email string) store.User {
	t.Helper()
	return a.CreateUser(t, email, store.RoleMember)
}

func TestInviteAcceptIsAtomic_RejectsASecondConcurrentAcceptOfTheSameInviteToken(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	inv := inviteInsert(t, a, u.ID, inviteToken('a'), a.Clock().Now().Add(48*time.Hour))
	a.Sensitive("first-secret-12", "second-secret-12")

	first, err := svc.AcceptInvite(context.Background(), guestSession(t, a), inv, "First", "first-secret-12")
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != "First" {
		t.Errorf("name %q, want First", first.Name)
	}
	// The stale invite, as it was read before the first accept: the second
	// accept must refuse rather than overwrite the password.
	if _, err := svc.AcceptInvite(context.Background(), guestSession(t, a), inv, "Second", "second-secret-12"); !errors.Is(err, auth.ErrInviteConsumed) {
		t.Fatalf("second accept: %v, want ErrInviteConsumed", err)
	}
	fresh := a.User(t, u.ID)
	if fresh.Name != "First" {
		t.Errorf("name %q after the refused accept", fresh.Name)
	}
	if !svc.CheckPassword(context.Background(), fresh, "first-secret-12") || svc.CheckPassword(context.Background(), fresh, "second-secret-12") {
		t.Error("the first accept's password did not survive the second")
	}
}

// TestInvite_ParallelAcceptOnce: two accepts of one token at the same time,
// exactly one wins and signs in.
func TestInvite_ParallelAcceptOnce(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	inv := inviteInsert(t, a, u.ID, inviteToken('b'), a.Clock().Now().Add(48*time.Hour))
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		sess := guestSession(t, a)
		wg.Go(func() {
			_, errs[i] = svc.AcceptInvite(context.Background(), sess, inv, fmt.Sprint("Name ", i), fmt.Sprint("password-", i, "-long"))
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, auth.ErrInviteConsumed):
			t.Fatalf("accept: %v", err)
		}
	}
	if won != 1 || sessionRows(t, a, u.ID) != 1 {
		t.Fatalf("%d accepts won, %d sessions signed in", won, sessionRows(t, a, u.ID))
	}
}

func TestInviteResendKeepsOldOnFailure_KeepsTheOldInviteAliveWhenMailSendFailsDuringResend(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	original := inviteInsert(t, a, u.ID, inviteToken('c'), a.Clock().Now().Add(48*time.Hour))
	outage := errors.New("SMTP outage")
	a.Mail().FailNext(outage)

	if _, err := svc.ResendInvite(context.Background(), u.ID, inviteURL); !errors.Is(err, outage) {
		t.Fatalf("resend: %v, want the send error", err)
	}
	current, ok := inviteOf(t, a, u.ID)
	if !ok || current != original {
		t.Fatalf("invite after the failed resend: %+v, %v; want %+v", current, ok, original)
	}
}

func TestInviteResendKeepsOldOnFailure_ReplacesTheInviteWhenMailSendSucceeds(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	original := inviteInsert(t, a, u.ID, inviteToken('d'), a.Clock().Now().Add(48*time.Hour))

	inv, err := svc.ResendInvite(context.Background(), u.ID, inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Token == original.Token {
		t.Error("the resent invite kept the old token")
	}
	if n := inviteCount(t, a, "user_invites", "token = ?", original.Token); n != 0 {
		t.Error("the old invite is still stored")
	}
	if sent := a.Mail().To(u.Email); len(sent) != 1 || !strings.Contains(sent[0].HTML, inviteURL(inv.Token)) {
		t.Fatalf("mails to the user: %+v", sent)
	}
}

func TestInviteResendRequiresInvite_RefusesToResendAnInviteForAUserWhoNeverHadOne(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "plain@example.test")

	_, err := svc.ResendInvite(context.Background(), u.ID, inviteURL)
	var refused *auth.RefusedError
	if !errors.As(err, &refused) || !strings.Contains(refused.Message, "not invited") {
		t.Fatalf("resend: %v, want the not-invited refusal", err)
	}
	if sent := a.Mail().Sent(); len(sent) != 0 {
		t.Fatalf("mail sent: %+v", sent)
	}
}

func TestInviteResendRequiresInvite_StillResendsSuccessfullyWhenTheUserDoesHaveAPendingInvite(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	old := inviteInsert(t, a, u.ID, inviteToken('e'), a.Clock().Now().Add(48*time.Hour))

	inv, err := svc.ResendInvite(context.Background(), u.ID, inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Token == old.Token {
		t.Error("the resent invite kept the old token")
	}
	if len(a.Mail().To(u.Email)) != 1 {
		t.Error("no invite mail sent")
	}
}

// TestInvite_ResendRefusals: the three refusals, in PHP's order, with
// PHP's texts, and nothing mailed.
func TestInvite_ResendRefusals(t *testing.T) {
	a, svc := setup(t)
	gone := a.CreateUser(t, "gone@example.test", store.RoleMember, testkit.Deactivated())
	inviteInsert(t, a, gone.ID, inviteToken('f'), a.Clock().Now().Add(48*time.Hour))
	plain := inviteMember(t, a, "plain@example.test")
	accepted := inviteMember(t, a, "accepted@example.test")
	inv := inviteInsert(t, a, accepted.ID, inviteToken('g'), a.Clock().Now().Add(48*time.Hour))
	write(t, a, func(tx *store.Tx) error {
		_, err := store.ClaimInvite(tx.Context(), tx, inv.ID, a.Clock().Now())
		return err
	})
	for _, c := range []struct {
		id   int64
		want string
	}{
		{gone.ID, "Reactivate the user before resending their invite."},
		{plain.ID, "This user was not invited; cannot resend an invite."},
		{accepted.ID, "User has already accepted their invite."},
	} {
		_, err := svc.ResendInvite(context.Background(), c.id, inviteURL)
		var refused *auth.RefusedError
		if !errors.As(err, &refused) || refused.Message != c.want || err.Error() != c.want {
			t.Errorf("user %d: %v, want %q", c.id, err, c.want)
		}
	}
	if len(a.Mail().Sent()) != 0 {
		t.Error("a refused resend sent mail")
	}
}

// TestInvite_ResendTwiceInARow: two resends leave exactly one invite, the
// second's.
func TestInvite_ResendTwiceInARow(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	inviteInsert(t, a, u.ID, inviteToken('h'), a.Clock().Now().Add(48*time.Hour))
	if _, err := svc.ResendInvite(context.Background(), u.ID, inviteURL); err != nil {
		t.Fatal(err)
	}
	second, err := svc.ResendInvite(context.Background(), u.ID, inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	if n := inviteCount(t, a, "user_invites", ""); n != 1 {
		t.Fatalf("%d invite rows", n)
	}
	if got, _ := inviteOf(t, a, u.ID); got != second {
		t.Fatalf("stored %+v, want %+v", got, second)
	}
}

// TestInvite_ResendRecheckInsideWrite: a user deactivated between the
// resend's mail and its Write keeps the invite row as it was, and the
// resend is refused.
func TestInvite_ResendRecheckInsideWrite(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	old := inviteInsert(t, a, u.ID, inviteToken('i'), a.Clock().Now().Add(48*time.Hour))
	a.Mail().OnSend(func(mail.Message) error {
		write(t, a, func(tx *store.Tx) error {
			_, err := tx.ExecContext(tx.Context(), `UPDATE users SET deactivated_at = ? WHERE id = ?`, store.FormatTime(a.Clock().Now()), u.ID)
			return err
		})
		return nil
	})
	_, err := svc.ResendInvite(context.Background(), u.ID, inviteURL)
	var refused *auth.RefusedError
	if !errors.As(err, &refused) || refused.Message != "Reactivate the user before resending their invite." {
		t.Fatalf("resend: %v, want the deactivated refusal", err)
	}
	if got, ok := inviteOf(t, a, u.ID); !ok || got != old || inviteCount(t, a, "user_invites", "") != 1 {
		t.Fatalf("invite %+v, %v; want %+v alone", got, ok, old)
	}
}

// TestInvite_CreatesStubUserAndMails: the stub user and its invite, and
// the mail to the bare address, with the expiry Carbon prints from a
// sub-second now.
func TestInvite_CreatesStubUserAndMails(t *testing.T) {
	a, svc := setup(t)
	a.Clock().Set(testkit.Start.Add(250 * time.Millisecond))
	inv, err := svc.Invite(context.Background(), auth.NewInvite{Name: "New Person", Email: "new@example.test", Role: store.RoleAdmin}, inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(inv.Token)
	u := a.User(t, inv.UserID)
	if u.Name != "New Person" || u.Email != "new@example.test" || u.Role != store.RoleAdmin || u.EmailVerifiedAt.Valid {
		t.Errorf("stub user %+v", u)
	}
	if !strings.HasPrefix(u.Password, "$2y$") || svc.NeedsRehash(u.Password) {
		t.Errorf("stub password %q is not a bcrypt hash at the configured cost", u.Password)
	}
	if len(inv.Token) != auth.InviteTokenLength || inv.ExpiresAt != "2026-01-17 12:00:00" || inv.AcceptedAt.Valid {
		t.Errorf("invite %+v", inv)
	}
	if got, _ := inviteOf(t, a, u.ID); got != inv {
		t.Errorf("stored %+v, returned %+v", got, inv)
	}
	sent := a.Mail().Sent()
	if len(sent) != 1 {
		t.Fatalf("%d mails", len(sent))
	}
	m := sent[0]
	if m.To != (mail.Address{Email: "new@example.test"}) || m.Subject != "You've been invited to Klog" {
		t.Errorf("mail to %+v, subject %q", m.To, m.Subject)
	}
	for _, want := range []string{"Hi New Person,", inviteURL(inv.Token), "expires 1 day from now (Sat, Jan 17, 2026 12:00 PM)"} {
		if !strings.Contains(m.HTML, want) {
			t.Errorf("mail lacks %q:\n%s", want, m.HTML)
		}
	}
}

// TestInvite_DefaultRoleIsMember: an invite without a role makes a member.
func TestInvite_DefaultRoleIsMember(t *testing.T) {
	a, svc := setup(t)
	inv, err := svc.Invite(context.Background(), auth.NewInvite{Name: "M", Email: "m@example.test"}, inviteURL)
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(inv.Token)
	if u := a.User(t, inv.UserID); u.Role != store.RoleMember {
		t.Errorf("role %q", u.Role)
	}
}

// TestInvite_MailFailureLeavesNothing: a failed send leaves users,
// user_invites and both sequences exactly as PHP's rollback would, whether
// the tables had a sequence row before or not.
func TestInvite_MailFailureLeavesNothing(t *testing.T) {
	for _, withInvites := range []bool{false, true} {
		t.Run(fmt.Sprint("existing invites ", withInvites), func(t *testing.T) {
			a, svc := setup(t)
			a.CreateUser(t, "admin@example.test", store.RoleAdmin)
			if withInvites {
				other := inviteMember(t, a, "other@example.test")
				inviteInsert(t, a, other.ID, inviteToken('j'), a.Clock().Now().Add(48*time.Hour))
			}
			before := inviteState(t, a)
			outage := errors.New("SMTP outage")
			a.Mail().FailNext(outage)
			if _, err := svc.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "new@example.test"}, inviteURL); !errors.Is(err, outage) {
				t.Fatalf("invite: %v, want the send error", err)
			}
			if after := inviteState(t, a); after != before {
				t.Fatalf("state changed:\nbefore\n%s\nafter\n%s", before, after)
			}
			// The next invite takes the ids the failed one would have, as
			// after PHP's rollback.
			inv, err := svc.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "new@example.test"}, inviteURL)
			if err != nil {
				t.Fatal(err)
			}
			a.Sensitive(inv.Token)
			wantUser, wantInvite := int64(2), int64(1)
			if withInvites {
				wantUser, wantInvite = 3, 2
			}
			if inv.UserID != wantUser || inv.ID != wantInvite {
				t.Errorf("next invite: user %d, invite %d; want %d, %d", inv.UserID, inv.ID, wantUser, wantInvite)
			}
		})
	}
}

// TestInvite_CompensationSparesConcurrentResend: a resend that lands while
// the first send is failing wins. Its invite and the user stay, and the
// sequences are not put back.
func TestInvite_CompensationSparesConcurrentResend(t *testing.T) {
	a, svc := setup(t)
	var calls atomic.Int32
	var resent store.UserInvite
	var resendErr error
	a.Mail().OnSend(func(m mail.Message) error {
		if calls.Add(1) != 1 {
			return nil
		}
		u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), m.To.Email)
		if err != nil || !ok {
			t.Errorf("the invited user is not stored during the send: %v", err)
			return errors.New("no user")
		}
		resent, resendErr = svc.ResendInvite(context.Background(), u.ID, inviteURL)
		return errors.New("SMTP outage")
	})
	if _, err := svc.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "new@example.test"}, inviteURL); err == nil {
		t.Fatal("the invite succeeded although its send failed")
	}
	if resendErr != nil {
		t.Fatal(resendErr)
	}
	a.Sensitive(resent.Token)
	got, ok := inviteOf(t, a, resent.UserID)
	if !ok || got != resent || inviteCount(t, a, "users", "id = ?", resent.UserID) != 1 {
		t.Fatalf("after the failed first send: invite %+v, %v; want %+v and its user", got, ok, resent)
	}
	if n := inviteCount(t, a, "sqlite_sequence", "name = 'user_invites' AND seq = ?", resent.ID); n != 1 {
		t.Error("the user_invites sequence was put back under the resent invite")
	}
	if n := inviteCount(t, a, "sqlite_sequence", "name = 'users' AND seq = ?", resent.UserID); n != 1 {
		t.Error("the users sequence was put back under the kept user")
	}
}

// TestInvite_CompensationSparesChangedStub: a password reset of the stub
// during the failing send keeps both the user and its invite (PHP's
// transaction would block the reset until its rollback removed both; the
// compensation never removes only one of them).
func TestInvite_CompensationSparesChangedStub(t *testing.T) {
	a, svc := setup(t)
	var resetErr error
	a.Mail().OnSend(func(m mail.Message) error {
		u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), m.To.Email)
		if err != nil || !ok {
			t.Errorf("the invited user is not stored during the send: %v", err)
			return errors.New("no user")
		}
		resetErr = svc.ResetPassword(context.Background(), u.ID, "a-new-password")
		return errors.New("SMTP outage")
	})
	if _, err := svc.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "new@example.test"}, inviteURL); err == nil {
		t.Fatal("the invite succeeded although its send failed")
	}
	if resetErr != nil {
		t.Fatal(resetErr)
	}
	u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), "new@example.test")
	if err != nil || !ok {
		t.Fatalf("the reset user was deleted: %v", err)
	}
	if _, ok := inviteOf(t, a, u.ID); !ok {
		t.Fatal("the invite was deleted while its user stayed")
	}
}

// TestInvite_ParallelSameEmail: two invites of one email at once make one
// user and one invite; the loser fails on users_email_unique before any
// mail, which is not a validation error (D35).
func TestInvite_ParallelSameEmail(t *testing.T) {
	a, svc := setup(t)
	var wg sync.WaitGroup
	invs := make([]store.UserInvite, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() {
			invs[i], errs[i] = svc.Invite(context.Background(), auth.NewInvite{Name: "N", Email: "same@example.test"}, inviteURL)
		})
	}
	wg.Wait()
	ok := 0
	for i, err := range errs {
		if err == nil {
			ok++
			a.Sensitive(invs[i].Token)
			continue
		}
		if !a.Store.IsUnique(err) {
			t.Errorf("the loser's error is %v, not the unique email violation", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d invites succeeded: %v", ok, errs)
	}
	if u, i := inviteCount(t, a, "users", ""), inviteCount(t, a, "user_invites", ""); u != 1 || i != 1 {
		t.Fatalf("%d users, %d invites", u, i)
	}
	if n := len(a.Mail().Sent()); n != 1 {
		t.Fatalf("%d mails", n)
	}
}

// TestInvite_ByTokenExpiryIsStrict: an invite is usable up to and at the
// instant it expires and not a millisecond later (Carbon isPast is a strict
// "before now"); an accepted invite and a deactivated user's invite are
// never usable.
func TestInvite_ByTokenExpiryIsStrict(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	expires := a.Clock().Now().Add(time.Hour)
	inv := inviteInsert(t, a, u.ID, inviteToken('k'), expires)
	ctx := context.Background()

	a.Clock().Set(expires)
	if got, gu, ok, err := svc.InviteByToken(ctx, inv.Token); err != nil || !ok || got != inv || gu.ID != u.ID {
		t.Fatalf("at the expiry instant: %+v, %+v, %v, %v", got, gu, ok, err)
	}
	a.Clock().Set(expires.Add(time.Millisecond))
	if _, _, ok, err := svc.InviteByToken(ctx, inv.Token); err != nil || ok {
		t.Fatalf("just after expiry: usable %v, %v", ok, err)
	}
	if _, _, ok, err := svc.InviteByToken(ctx, "nope"); err != nil || ok {
		t.Fatalf("unknown token: usable %v, %v", ok, err)
	}

	a.Clock().Set(testkit.Start)
	gone := a.CreateUser(t, "gone@example.test", store.RoleMember, testkit.Deactivated())
	goneInv := inviteInsert(t, a, gone.ID, inviteToken('l'), a.Clock().Now().Add(time.Hour))
	if _, _, ok, err := svc.InviteByToken(ctx, goneInv.Token); err != nil || ok {
		t.Fatalf("deactivated user's invite: usable %v, %v", ok, err)
	}
	write(t, a, func(tx *store.Tx) error {
		_, err := store.ClaimInvite(tx.Context(), tx, inv.ID, a.Clock().Now())
		return err
	})
	if _, _, ok, err := svc.InviteByToken(ctx, inv.Token); err != nil || ok {
		t.Fatalf("accepted invite: usable %v, %v", ok, err)
	}
}

// TestInvite_AcceptLogsInWithFreshEpoch: the accept signs the session in
// at the epoch of the users row read back in its Write, and writes the
// name, the password, email_verified_at and the claim.
func TestInvite_AcceptLogsInWithFreshEpoch(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	inv := inviteInsert(t, a, u.ID, inviteToken('m'), a.Clock().Now().Add(48*time.Hour))
	revoke(t, a, u.ID, auth.Revocation{})
	revoke(t, a, u.ID, auth.Revocation{})
	a.Clock().Advance(time.Minute)
	a.Sensitive("brand-new-pass")

	sess := guestSession(t, a)
	got, err := svc.AcceptInvite(context.Background(), sess, inv, "Renamed", "brand-new-pass")
	if err != nil {
		t.Fatal(err)
	}
	if sess.UserID != u.ID || sess.AuthEpoch != 2 || got.SessionEpoch != 2 || sess.TwoFactorOK {
		t.Fatalf("session user %d epoch %d (row %d), two-factor passed %v", sess.UserID, sess.AuthEpoch, got.SessionEpoch, sess.TwoFactorOK)
	}
	now := store.FormatTime(a.Clock().Now())
	row := a.User(t, u.ID)
	if row != got || row.Name != "Renamed" || !svc.CheckPassword(context.Background(), row, "brand-new-pass") ||
		row.EmailVerifiedAt != store.NewText(now) || row.UpdatedAt != store.NewText(now) {
		t.Fatalf("users row %+v, returned %+v", row, got)
	}
	if stored, _ := inviteOf(t, a, u.ID); stored.AcceptedAt != store.NewText(now) || stored.UpdatedAt != store.NewText(now) {
		t.Fatalf("invite %+v", stored)
	}
	if reloaded, ok := reload(t, a, sess); !ok || auth.Stale(reloaded, row) {
		t.Fatal("the accepted session is gone or stale")
	}
}

// TestInvite_AcceptNulPasswordClaimsNothing: a NUL byte is Laravel's
// "Bcrypt hashing not supported." before the Write, so the invite stays
// usable.
func TestInvite_AcceptNulPasswordClaimsNothing(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	inv := inviteInsert(t, a, u.ID, inviteToken('n'), a.Clock().Now().Add(48*time.Hour))
	_, err := svc.AcceptInvite(context.Background(), guestSession(t, a), inv, "N", "pass\x00word")
	if !errors.Is(err, auth.ErrNulByte) || err.Error() != "Bcrypt hashing not supported." {
		t.Fatalf("accept: %v", err)
	}
	if stored, _ := inviteOf(t, a, u.ID); stored != inv {
		t.Fatalf("invite changed: %+v", stored)
	}
}

// TestInvite_AcceptLongPasswordCutAt72: PHP hashes the first 72 bytes of
// a longer password, so the accept succeeds and those 72 bytes sign in.
func TestInvite_AcceptLongPasswordCutAt72(t *testing.T) {
	a, svc := setup(t)
	u := inviteMember(t, a, "invited@example.test")
	inv := inviteInsert(t, a, u.ID, inviteToken('o'), a.Clock().Now().Add(48*time.Hour))
	long := strings.Repeat("p", 100)
	a.Sensitive(long, long[:72])
	got, err := svc.AcceptInvite(context.Background(), guestSession(t, a), inv, "N", long)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.CheckPassword(context.Background(), got, long[:72]) || !svc.CheckPassword(context.Background(), got, long) {
		t.Fatal("the first 72 bytes do not sign in")
	}
}

// TestInvite_PurgeExpired: expired unaccepted invites go, with their user
// when it has no memory at all. A user whose only memory is trashed is
// kept (D49: PHP's withCount skips trashed rows and its delete then fails
// on the RESTRICT key, ending the loop); accepted and live invites stay.
func TestInvite_PurgeExpired(t *testing.T) {
	a, svc := setup(t)
	now := a.Clock().Now()
	expired := now.Add(-24 * time.Hour)
	stub := inviteMember(t, a, "stub@example.test")
	inviteInsert(t, a, stub.ID, inviteToken('p'), expired)
	trashed := inviteMember(t, a, "trashed@example.test")
	inviteInsert(t, a, trashed.ID, inviteToken('q'), expired)
	author := inviteMember(t, a, "author@example.test")
	inviteInsert(t, a, author.ID, inviteToken('r'), expired)
	accepted := inviteMember(t, a, "accepted@example.test")
	acc := inviteInsert(t, a, accepted.ID, inviteToken('s'), expired)
	live := inviteMember(t, a, "live@example.test")
	inviteInsert(t, a, live.ID, inviteToken('t'), now.Add(time.Hour))
	stamp := store.FormatTime(now)
	write(t, a, func(tx *store.Tx) error {
		if _, err := store.ClaimInvite(tx.Context(), tx, acc.ID, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(tx.Context(), `INSERT INTO memories (user_id, created_at, updated_at, deleted_at) VALUES (?1, ?2, ?2, ?2)`, trashed.ID, stamp); err != nil {
			return err
		}
		_, err := tx.ExecContext(tx.Context(), `INSERT INTO memories (user_id, created_at, updated_at) VALUES (?1, ?2, ?2)`, author.ID, stamp)
		return err
	})

	n, err := svc.PurgeExpiredInvites(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("purged %d, want 3", n)
	}
	for _, c := range []struct {
		u            store.User
		user, invite bool
	}{
		{stub, false, false},
		{trashed, true, false},
		{author, true, false},
		{accepted, true, true},
		{live, true, true},
	} {
		if got := inviteCount(t, a, "users", "id = ?", c.u.ID) == 1; got != c.user {
			t.Errorf("%s: user kept %v, want %v", c.u.Email, got, c.user)
		}
		if _, got := inviteOf(t, a, c.u.ID); got != c.invite {
			t.Errorf("%s: invite kept %v, want %v", c.u.Email, got, c.invite)
		}
	}
}

// TestInvite_UndoSurvivesCancelledRequest: a send that fails because the
// request was cancelled (the admin closed the tab) is still undone, so no
// stub user or invite is left behind.
func TestInvite_UndoSurvivesCancelledRequest(t *testing.T) {
	a, svc := setup(t)
	a.CreateUser(t, "admin@example.test", store.RoleAdmin)
	before := inviteState(t, a)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Mail().OnSend(func(mail.Message) error {
		cancel()
		return ctx.Err()
	})
	if _, err := svc.Invite(ctx, auth.NewInvite{Name: "N", Email: "new@example.test"}, inviteURL); !errors.Is(err, context.Canceled) {
		t.Fatalf("invite: %v, want the cancellation", err)
	}
	if after := inviteState(t, a); after != before {
		t.Fatalf("state changed:\nbefore\n%s\nafter\n%s", before, after)
	}
}

// inviteHookHasher is bcrypt that runs onHash first. AcceptInvite hashes
// before its Write, so the hook lands between the token lookup and the
// claim.
type inviteHookHasher struct {
	auth.Bcrypt
	onHash func()
}

func (h inviteHookHasher) Hash(pw []byte, cost int) (string, error) {
	h.onHash()
	return h.Bcrypt.Hash(pw, cost)
}

// TestInvite_AcceptRevokedMeanwhileUsesRowEpoch: a revocation that commits
// after the token lookup but before the accept's Write (PHP's fresh() sees
// it) moves the epoch the session is signed in at, so the new session is
// not stale on its next request.
func TestInvite_AcceptRevokedMeanwhileUsesRowEpoch(t *testing.T) {
	var a *testkit.App
	var userID int64
	a = testkit.New(t, testkit.WithHasher(inviteHookHasher{onHash: func() { revoke(t, a, userID, auth.Revocation{}) }}))
	svc := a.Auth()
	u := inviteMember(t, a, "invited@example.test")
	userID = u.ID
	inv := inviteInsert(t, a, u.ID, inviteToken('u'), a.Clock().Now().Add(48*time.Hour))
	a.Sensitive("brand-new-pass")
	sess := guestSession(t, a)
	got, err := svc.AcceptInvite(context.Background(), sess, inv, "N", "brand-new-pass")
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionEpoch != 1 || sess.AuthEpoch != 1 {
		t.Fatalf("row epoch %d, session epoch %d; want 1 and 1", got.SessionEpoch, sess.AuthEpoch)
	}
	if reloaded, ok := reload(t, a, sess); !ok || auth.Stale(reloaded, a.User(t, u.ID)) {
		t.Fatal("the accepted session is gone or stale")
	}
}
