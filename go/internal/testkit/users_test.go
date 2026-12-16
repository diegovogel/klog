package testkit_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"

	"golang.org/x/crypto/bcrypt"
)

func revoke(t *testing.T, a *testkit.App, id int64) {
	t.Helper()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := a.Auth().Revoke(tx.Context(), tx, id, auth.Revocation{}, auth.Keep{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTestkit_ActingAsUsesRowEpoch: ActingAs stores the epoch of the users
// row as it is now, not of the copy the test holds, so a signed-in test
// client is never stale by accident; AuthEpoch and PendingTwoFactor
// override it and the two-factor state.
func TestTestkit_ActingAsUsesRowEpoch(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "user@example.test", store.RoleMember)
	revoke(t, a, u.ID)
	revoke(t, a, u.ID)
	if u.SessionEpoch != 0 {
		t.Fatalf("the copy's epoch is %d", u.SessionEpoch)
	}

	s := a.Client(t).ActingAs(u).Session()
	if s.UserID != u.ID || s.AuthEpoch != 2 || !s.TwoFactorOK {
		t.Errorf("session user %d, epoch %d, 2FA %v; want %d, 2, true", s.UserID, s.AuthEpoch, s.TwoFactorOK, u.ID)
	}
	if auth.Stale(s, a.User(t, u.ID)) {
		t.Error("ActingAs gave a stale session")
	}

	s = a.Client(t).ActingAs(u, testkit.AuthEpoch(1), testkit.PendingTwoFactor()).Session()
	if s.AuthEpoch != 1 || s.TwoFactorOK {
		t.Errorf("epoch %d, 2FA %v; want 1, false", s.AuthEpoch, s.TwoFactorOK)
	}
	if !auth.Stale(s, a.User(t, u.ID)) {
		t.Error("AuthEpoch(1) below the row's 2 is not stale")
	}
}

// TestTestkit_CreateUserOptions: every option writes what the PHP
// factory and TwoFactorService would.
func TestTestkit_CreateUserOptions(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	id := func(u store.User) string { return strconv.FormatInt(u.ID, 10) }

	plain := a.CreateUser(t, "plain@example.test", store.RoleAdmin)
	if plain.Name != "Test User" || plain.Role != store.RoleAdmin || !plain.EmailVerifiedAt.Valid || plain.DeactivatedAt.Valid ||
		len(plain.RememberToken.V) != 10 || plain.TwoFactorMethod.Valid || plain.TwoFactorRecoveryCodes.Valid || plain.TwoFactorSecret.Valid {
		t.Errorf("default user %+v", plain)
	}
	if !a.Auth().CheckPassword(context.Background(), plain, "password") {
		t.Error(`the default password is not "password"`)
	}
	if cost, err := bcrypt.Cost([]byte(plain.Password)); err != nil || cost != testkit.DefaultBcryptCost {
		t.Errorf("fixture hash cost %d, %v", cost, err)
	}

	expires := testkit.Start.Add(24 * time.Hour)
	full := a.CreateUser(t, "full@example.test", store.RoleMember,
		testkit.Password("s3cret-pass"), testkit.Name("Ann"), testkit.Deactivated(), testkit.RememberToken("rt-0123456789"),
		testkit.TwoFactor(store.TwoFactorAuthenticator), testkit.TOTPSecret("JBSWY3DPEHPK3PXP"),
		testkit.RecoveryCodes("AAAAA-BBBBB", "CCCCC-DDDDD"), testkit.RememberedDevice("device-token-xyz", expires))
	stamp := store.FormatTime(testkit.Start)
	if full.Name != "Ann" || full.DeactivatedAt.V != stamp || full.RememberToken.V != "rt-0123456789" ||
		full.TwoFactorMethod.V != "authenticator" || full.TwoFactorConfirmedAt.V != stamp {
		t.Errorf("user %+v", full)
	}
	if !a.Auth().CheckPassword(context.Background(), full, "s3cret-pass") {
		t.Error("Password was not hashed")
	}
	if secret, err := a.Box.Open(full.TwoFactorSecret.V, "users.two_factor_secret:"+id(full)); err != nil || string(secret) != "JBSWY3DPEHPK3PXP" {
		t.Errorf("TOTP secret %q, %v", secret, err)
	}
	var hashes []string
	raw, err := a.Box.Open(full.TwoFactorRecoveryCodes.V, "users.two_factor_recovery_codes:"+id(full))
	if err != nil || json.Unmarshal(raw, &hashes) != nil || len(hashes) != 2 ||
		!(auth.Bcrypt{}).Compare(hashes[0], []byte("AAAAA-BBBBB")) || !(auth.Bcrypt{}).Compare(hashes[1], []byte("CCCCC-DDDDD")) {
		t.Errorf("recovery codes %s, %v", raw, err)
	}
	d, ok, err := store.DeviceByHash(ctx, a.Store.Read(), full.ID, auth.DeviceHash("device-token-xyz"), testkit.Start)
	if err != nil || !ok || d.ExpiresAt != store.FormatTime(expires) {
		t.Errorf("remembered device %+v, %v, %v", d, ok, err)
	}

	email := a.CreateUser(t, "email@example.test", store.RoleMember, testkit.TwoFactor(store.TwoFactorEmail), testkit.NoRememberToken())
	if email.RememberToken.Valid || email.TwoFactorMethod.V != "email" {
		t.Errorf("user %+v", email)
	}
	raw, err = a.Box.Open(email.TwoFactorRecoveryCodes.V, "users.two_factor_recovery_codes:"+id(email))
	if err != nil || json.Unmarshal(raw, &hashes) != nil || len(hashes) != 8 {
		t.Errorf("TwoFactor alone gave %s, %v; want the factory's eight codes", raw, err)
	}
	if empty := a.CreateUser(t, "empty@example.test", store.RoleMember, testkit.RememberToken("")); !empty.RememberToken.Valid || empty.RememberToken.V != "" {
		t.Errorf("RememberToken(\"\") stored %+v", empty.RememberToken)
	}
}

// TestTestkit_BcryptCostAndHasher: the app hashes at cost 4 unless
// WithBcryptCost says otherwise, fixtures included; WithHasher replaces the
// service's bcrypt but never the fixtures'.
func TestTestkit_BcryptCostAndHasher(t *testing.T) {
	a := testkit.New(t, testkit.WithBcryptCost(5))
	h, err := a.Auth().HashPassword(context.Background(), "another-password")
	if cost, cerr := bcrypt.Cost([]byte(h)); err != nil || cerr != nil || cost != 5 || a.BcryptCost() != 5 {
		t.Errorf("service hash at %d (%v, %v)", cost, cerr, err)
	}
	if cost, _ := bcrypt.Cost([]byte(a.CreateUser(t, "u@example.test", store.RoleMember).Password)); cost != 5 {
		t.Errorf("fixture hash at %d", cost)
	}

	var compares int
	rec := countingHasher{Bcrypt: auth.Bcrypt{}, compares: &compares}
	b := testkit.New(t, testkit.WithHasher(rec))
	u := b.CreateUser(t, "u@example.test", store.RoleMember)
	if compares != 0 {
		t.Fatalf("the fixture went through the test's hasher")
	}
	if !b.Auth().CheckPassword(context.Background(), u, "password") || compares != 1 {
		t.Errorf("CheckPassword through the hasher: %d compares", compares)
	}
}

type countingHasher struct {
	auth.Bcrypt
	compares *int
}

func (h countingHasher) Compare(hash string, pw []byte) bool {
	*h.compares++
	return h.Bcrypt.Compare(hash, pw)
}

// TestTestkit_MailAndSleepRecorders: the app's mail goes to the recorder,
// which fails on demand and runs a hook mid-send; the timebox's waits are
// recorded, not slept.
func TestTestkit_MailAndSleepRecorders(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	rec := a.Mail()
	if a.App.Mail != rec {
		t.Fatalf("the app sends through %T", a.App.Mail)
	}
	msg := func(to string) mail.Message { return mail.Message{To: mail.Address{Email: to}, Subject: "s"} }
	boom := errors.New("smtp down")
	rec.FailNext(boom)
	if err := rec.Send(ctx, msg("a@example.test")); !errors.Is(err, boom) || len(rec.Sent()) != 0 {
		t.Fatalf("FailNext: %v, %d sent", err, len(rec.Sent()))
	}
	var during int
	rec.OnSend(func(mail.Message) error { during = len(rec.Sent()); return nil })
	if err := rec.Send(ctx, msg("b@example.test")); err != nil {
		t.Fatal(err)
	}
	rec.OnSend(nil)
	if err := rec.Send(ctx, msg("c@example.test")); err != nil {
		t.Fatal(err)
	}
	if last, ok := rec.Last(); !ok || last.To.Email != "c@example.test" || len(rec.To("b@example.test")) != 1 || during != 0 {
		t.Errorf("last %+v, to b %d, during %d", last, len(rec.To("b@example.test")), during)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := rec.Send(cancelled, msg("d@example.test")); err == nil {
		t.Error("a cancelled send was recorded")
	}
	rec.Reset()
	if len(rec.Sent()) != 0 {
		t.Error("Reset kept messages")
	}

	a.Sleeps().Sleep(150 * time.Millisecond)
	if got := a.Sleeps().Calls(); len(got) != 1 || got[0] != 150*time.Millisecond {
		t.Errorf("sleeps %v", got)
	}

	if _, ok := testkit.New(t, testkit.WithRealMail()).App.Mail.(*mail.Log); !ok {
		t.Error("WithRealMail did not use the log transport")
	}
}

// TestTestkit_PasswordHashAndInvites: PasswordHash stores the hash as
// given, and CreateInvite writes UserInviteFactory's invite, expired or
// accepted on request.
func TestTestkit_PasswordHashAndInvites(t *testing.T) {
	a := testkit.New(t)
	old, err := auth.Bcrypt{}.Hash([]byte("secret123"), 5)
	if err != nil {
		t.Fatal(err)
	}
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.PasswordHash(old))
	if u.Password != old {
		t.Errorf("password %q, want %q", u.Password, old)
	}

	now := a.Clock().Now()
	inv := a.CreateInvite(t, u.ID)
	got, ok, err := store.InviteByToken(context.Background(), a.Store.Read(), inv.Token)
	if err != nil || !ok || got.ID != inv.ID || got.UserID != u.ID || len(got.Token) != 64 || got.AcceptedAt.Valid ||
		got.ExpiresAt != store.FormatTime(now.Add(48*time.Hour)) {
		t.Fatalf("invite %+v, %v, %v", got, ok, err)
	}

	other := a.CreateUser(t, "o@example.test", store.RoleMember)
	inv = a.CreateInvite(t, other.ID, testkit.InviteToken("tok"), testkit.InviteExpired(), testkit.InviteAccepted())
	got, ok, err = store.InviteByToken(context.Background(), a.Store.Read(), "tok")
	if err != nil || !ok || got.ExpiresAt != store.FormatTime(now.Add(-24*time.Hour)) ||
		got.AcceptedAt != store.NewText(store.FormatTime(now)) || inv.AcceptedAt != got.AcceptedAt {
		t.Fatalf("invite %+v, %v, %v", got, ok, err)
	}
}
