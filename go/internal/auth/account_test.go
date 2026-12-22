package auth_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// TestAccount_UpdateProfile: the name and email are written only when one
// differs from the user the request loaded, and nothing about the user's
// sessions changes.
func TestAccount_UpdateProfile(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	a.Clock().Advance(time.Second)
	ctx := context.Background()
	if err := svc.UpdateProfile(ctx, u, u.Name, u.Email); err != nil {
		t.Fatal(err)
	}
	if got := a.User(t, u.ID); got.UpdatedAt != u.UpdatedAt {
		t.Error("an unchanged profile was written")
	}
	if err := svc.UpdateProfile(ctx, u, u.Name, "U@example.test"); err != nil {
		t.Fatal(err)
	}
	got := a.User(t, u.ID)
	if got.Email != "U@example.test" || got.UpdatedAt == u.UpdatedAt || got.SessionEpoch != u.SessionEpoch || got.RememberToken != u.RememberToken {
		t.Errorf("after the change: %q, epoch %d", got.Email, got.SessionEpoch)
	}

	// A save of one field by a request that loaded the user before another
	// request changed the other one leaves that change in place.
	if err := svc.UpdateProfile(ctx, u, "Renamed", u.Email); err != nil {
		t.Fatal(err)
	}
	if got := a.User(t, u.ID); got.Name != "Renamed" || got.Email != "U@example.test" {
		t.Errorf("a stale save of the name left %q, %q", got.Name, got.Email)
	}
	if err := svc.UpdateProfile(ctx, u, u.Name, "new@example.test"); err != nil {
		t.Fatal(err)
	}
	if got := a.User(t, u.ID); got.Name != "Renamed" || got.Email != "new@example.test" {
		t.Errorf("a stale save of the address left %q, %q", got.Name, got.Email)
	}
}

// TestAccount_ChangePassword: the hash, the epoch, the remember token and
// the devices change together, the acting session lives on under a new id,
// and a pending invite goes with the old password.
func TestAccount_ChangePassword(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember, testkit.RememberedDevice("device-token", a.Clock().Now().AddDate(0, 0, 5)))
	a.CreateInvite(t, u.ID)
	sess, other := signIn(t, a, u), signIn(t, a, u)
	old := sess.ID()

	a.Sensitive("brand-new-password")
	if err := svc.ChangePassword(context.Background(), sess, u, "brand-new-password"); err != nil {
		t.Fatal(err)
	}
	row := a.User(t, u.ID)
	if !svc.CheckPassword(context.Background(), row, "brand-new-password") || row.SessionEpoch != u.SessionEpoch+1 ||
		row.RememberToken == u.RememberToken || len(deviceHashes(t, a, u.ID)) != 0 {
		t.Fatalf("epoch %d, token changed %v", row.SessionEpoch, row.RememberToken != u.RememberToken)
	}
	var invites int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM user_invites`).Scan(&invites); err != nil || invites != 0 {
		t.Errorf("%d invites left, %v", invites, err)
	}
	if got, ok := reload(t, a, sess); sess.ID() == old || !ok || auth.Stale(got, row) {
		t.Error("the acting session did not move to a new id and the new epoch")
	}
	if got, ok := reload(t, a, other); !ok || !auth.Stale(got, row) {
		t.Error("another session of the user is not stale")
	}
}

// TestAccount_PasswordStepsRefuseADeadSession: a session an earlier
// revocation killed, and one a concurrent request already renewed, change
// nothing.
func TestAccount_PasswordStepsRefuseADeadSession(t *testing.T) {
	ctx := context.Background()
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)

	stale := signIn(t, a, u)
	revoke(t, a, u.ID, auth.Revocation{})
	for name, step := range map[string]func() error{
		"change": func() error { return svc.ChangePassword(ctx, stale, u, "brand-new-password") },
		"log out others": func() error {
			_, err := svc.LogOutOtherDevices(ctx, stale, u, "password", "")
			return err
		},
	} {
		if err := step(); !errors.Is(err, session.ErrEpochMoved) {
			t.Errorf("%s with a stale session: %v, want ErrEpochMoved", name, err)
		}
	}

	u = a.User(t, u.ID)
	first := signIn(t, a, u)
	second, _ := reload(t, a, first)
	if err := svc.ChangePassword(ctx, first, u, "brand-new-password"); err != nil {
		t.Fatal(err)
	}
	before := a.User(t, u.ID)
	for name, step := range map[string]func() error{
		"change": func() error { return svc.ChangePassword(ctx, second, u, "another-password") },
		"log out others": func() error {
			_, err := svc.LogOutOtherDevices(ctx, second, u, "password", "")
			return err
		},
		"enable": func() error {
			_, err := svc.EnableTwoFactor(ctx, u.ID, store.TwoFactorEmail, "", func(tx *store.Tx) error {
				return a.Sessions().Migrate(tx, second)
			})
			return err
		},
		"regenerate": func() error {
			_, err := svc.RegenerateRecoveryCodes(ctx, u.ID, func(tx *store.Tx) error {
				return a.Sessions().Migrate(tx, second)
			})
			return err
		},
	} {
		if err := step(); !errors.Is(err, session.ErrGone) {
			t.Errorf("%s from a renewed session: %v, want ErrGone", name, err)
		}
	}
	after := a.User(t, u.ID)
	if after.Password != before.Password || after.SessionEpoch != before.SessionEpoch ||
		after.TwoFactorMethod.Valid || after.TwoFactorRecoveryCodes.Valid {
		t.Error("a refused step wrote the user")
	}
	if n := sessionRows(t, a, u.ID); n != 2 {
		t.Errorf("%d sessions of the user, want the stale one and the renewed one", n)
	}
}

// TestAccount_LogOutOtherDevices: the password is hashed again, the acting
// device and the remember token stay.
func TestAccount_LogOutOtherDevices(t *testing.T) {
	a, svc := setup(t)
	expires := a.Clock().Now().AddDate(0, 0, 5)
	u := a.CreateUser(t, "u@example.test", store.RoleMember,
		testkit.RememberedDevice("this-device", expires), testkit.RememberedDevice("that-device", expires))
	sess := signIn(t, a, u)

	row, err := svc.LogOutOtherDevices(context.Background(), sess, u, "password", "this-device")
	if err != nil {
		t.Fatal(err)
	}
	if row.Password == u.Password || row.Password != a.User(t, u.ID).Password || row.RememberToken != u.RememberToken ||
		row.SessionEpoch != u.SessionEpoch+1 {
		t.Errorf("returned row: epoch %d", row.SessionEpoch)
	}
	if got := deviceHashes(t, a, u.ID); !slices.Equal(got, []string{auth.DeviceHash("this-device")}) {
		t.Errorf("devices left %v", got)
	}
	if got, ok := reload(t, a, sess); !ok || auth.Stale(got, row) {
		t.Error("the acting session died")
	}
}

// TestAccount_RecoveryCodes: regenerating replaces the codes, with
// two-factor off too, and the count is the list's length.
func TestAccount_RecoveryCodes(t *testing.T) {
	ctx := context.Background()
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	if n, err := svc.RecoveryCodesLeft(u); n != 0 || err != nil || svc.RecoveryCodeTotal() != 8 {
		t.Fatalf("a user without codes: %d, %v", n, err)
	}
	codes, err := svc.RegenerateRecoveryCodes(ctx, u.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(codes...)
	row := a.User(t, u.ID)
	if n, err := svc.RecoveryCodesLeft(row); n != 8 || len(codes) != 8 || err != nil || row.TwoFactorMethod.Valid {
		t.Fatalf("%d left of %d, %v", n, len(codes), err)
	}
	if ok, err := svc.SpendRecoveryCode(ctx, row, codes[3]); !ok || err != nil {
		t.Fatalf("a new code: %v, %v", ok, err)
	}
	if n, _ := svc.RecoveryCodesLeft(a.User(t, u.ID)); n != 7 {
		t.Errorf("%d left after one", n)
	}
	broken := row
	broken.TwoFactorRecoveryCodes = store.NewText("k1:not-sealed")
	if _, err := svc.RecoveryCodesLeft(broken); err == nil {
		t.Error("a column that does not open was counted")
	}
}

func TestSaveRememberDays_Clamps(t *testing.T) {
	_, svc := setup(t)
	for days, want := range map[int]int{-3: 1, 0: 1, 1: 1, 45: 45, 365: 365, 1000: 365} {
		if err := svc.SaveRememberDays(context.Background(), days); err != nil {
			t.Fatal(err)
		}
		if got := svc.RememberDays(context.Background()); got != want {
			t.Errorf("saved %d, read %d, want %d", days, got, want)
		}
	}
}

// TestSealForSession: a sealed value opens only with its own label and
// session, and holds no plain text.
func TestSealForSession(t *testing.T) {
	_, svc := setup(t)
	sealed, err := svc.SealForSession("label", "aaaa", []byte("the secret value"))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := svc.OpenForSession("label", "aaaa", sealed); !ok || string(got) != "the secret value" {
		t.Fatalf("opened %q, %v", got, ok)
	}
	for name, open := range map[string][3]string{
		"another session": {"label", "bbbb", sealed},
		"another label":   {"other", "aaaa", sealed},
		"plain text":      {"label", "aaaa", "the secret value"},
		"nothing":         {"label", "aaaa", ""},
	} {
		if _, ok := svc.OpenForSession(open[0], open[1], open[2]); ok {
			t.Errorf("%s opened", name)
		}
	}
}
