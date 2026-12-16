package auth_test

import (
	"context"
	"errors"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// everyDevice is revokeSessions()'s default: the token cycled and every
// remembered device forgotten.
var everyDevice = auth.Revocation{CycleToken: true, DeleteDevices: true}

func coreRevoke(t *testing.T, e *coreEnv, userID int64, r auth.Revocation, k auth.Keep) int64 {
	t.Helper()
	var epoch int64
	coreWrite(t, e, func(tx *store.Tx) (err error) {
		epoch, err = e.svc.Revoke(tx.Context(), tx, userID, r, k)
		return err
	})
	return epoch
}

func TestSessionEpoch_Revocation_IncrementsTheEpochInTheSameUpdateThatWritesSessionInvalidatedAt(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	if first, second := coreRevoke(t, e, u.ID, everyDevice, auth.Keep{}), coreRevoke(t, e, u.ID, everyDevice, auth.Keep{}); first != 1 || second != 2 {
		t.Fatalf("revocations returned %d, %d; want 1, 2", first, second)
	}
	fresh := coreRead(t, e, u.ID)
	if fresh.SessionEpoch != 2 || fresh.SessionInvalidatedAt.V != store.FormatTime(e.clock.Now()) {
		t.Fatalf("after two revocations: %+v", fresh)
	}
}

// TestRevoke_OneUpdate: a trigger counts the UPDATEs of the users row; a
// revocation with every option makes exactly one.
func TestRevoke_OneUpdate(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	coreWrite(t, e, func(tx *store.Tx) error {
		for _, q := range []string{
			`CREATE TABLE user_updates (n INTEGER NOT NULL)`,
			`INSERT INTO user_updates (n) VALUES (0)`,
			`CREATE TRIGGER count_user_updates AFTER UPDATE ON users BEGIN UPDATE user_updates SET n = n + 1; END`,
		} {
			if _, err := tx.ExecContext(tx.Context(), q); err != nil {
				return err
			}
		}
		return nil
	})
	hash, err := e.svc.HashPassword(context.Background(), "new-password")
	if err != nil {
		t.Fatal(err)
	}
	coreRevoke(t, e, u.ID, auth.Revocation{Password: store.NewText(hash), CycleToken: true, DeleteDevices: true}, auth.Keep{})
	coreRevoke(t, e, u.ID, auth.Revocation{Deactivate: true, CycleToken: true, DeleteDevices: true}, auth.Keep{})
	var n int
	if err := e.db.Read().QueryRowContext(context.Background(), `SELECT n FROM user_updates`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("two revocations made %d UPDATEs of the users row, want 2", n)
	}
}

func TestRevoke_SameSecondLoginDies(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	before := coreSignIn(t, e, u)
	// Same clock reading: no time passes between the login and the
	// revocation.
	coreRevoke(t, e, u.ID, everyDevice, auth.Keep{})
	after := coreSignIn(t, e, u)

	row := coreRead(t, e, u.ID)
	reloaded, ok := coreReload(t, e, before)
	if !ok || !auth.Stale(reloaded, row) {
		t.Fatal("a session signed in the same second before a revocation is not stale")
	}
	reloaded, ok = coreReload(t, e, after)
	if !ok || auth.Stale(reloaded, row) {
		t.Fatal("a session signed in after the revocation is stale")
	}
}

func TestRevoke_ActingSessionKept(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	acting := coreSignIn(t, e, u)
	other := coreSignIn(t, e, u)
	hash, err := e.svc.HashPassword(context.Background(), "new-password")
	if err != nil {
		t.Fatal(err)
	}
	epoch := coreRevoke(t, e, u.ID, auth.Revocation{Password: store.NewText(hash), CycleToken: true, DeleteDevices: true}, auth.Keep{Session: acting})
	if acting.AuthEpoch != epoch || epoch != 1 {
		t.Fatalf("acting session in memory at epoch %d, revocation returned %d", acting.AuthEpoch, epoch)
	}
	row := coreRead(t, e, u.ID)
	if reloaded, ok := coreReload(t, e, acting); !ok || reloaded.AuthEpoch != 1 || auth.Stale(reloaded, row) {
		t.Fatal("the acting session did not survive its own revocation")
	}
	if reloaded, ok := coreReload(t, e, other); !ok || !auth.Stale(reloaded, row) {
		t.Fatal("another session survived the revocation (its row stays until its next request kicks it)")
	}
}

func TestRevoke_DeleteDevicesSparesKeptDevice(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	other := coreUser(t, e, "b@example.com", store.RoleMember)
	for _, h := range []string{"current", "laptop", "phone"} {
		coreAddDevice(t, e, u.ID, h)
	}
	coreAddDevice(t, e, other.ID, "theirs")
	acting := coreSignIn(t, e, u)

	// Log out other devices: the same password rehashed, the token kept.
	hash, err := e.svc.HashPassword(context.Background(), "password")
	if err != nil {
		t.Fatal(err)
	}
	coreRevoke(t, e, u.ID, auth.Revocation{Password: store.NewText(hash), DeleteDevices: true}, auth.Keep{Session: acting, DeviceHash: "current"})
	if got := coreDevices(t, e, u.ID); len(got) != 1 || got[0] != "current" {
		t.Fatalf("devices left = %v, want only the kept one", got)
	}
	if got := coreDevices(t, e, other.ID); len(got) != 1 {
		t.Fatalf("another user's devices = %v", got)
	}

	// Without DeleteDevices nothing goes; without a kept hash everything does.
	coreRevoke(t, e, u.ID, auth.Revocation{}, auth.Keep{})
	if got := coreDevices(t, e, u.ID); len(got) != 1 {
		t.Fatalf("a revocation without DeleteDevices deleted devices: %v", got)
	}
	coreRevoke(t, e, u.ID, auth.Revocation{DeleteDevices: true}, auth.Keep{})
	if got := coreDevices(t, e, u.ID); len(got) != 0 {
		t.Fatalf("devices left = %v, want none", got)
	}
}

func TestRevoke_TokenOnlyWhenCycled(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	coreWrite(t, e, func(tx *store.Tx) error { return store.CycleRememberToken(tx.Context(), tx, u.ID, "kept") })
	coreRevoke(t, e, u.ID, auth.Revocation{DeleteDevices: true}, auth.Keep{})
	if got := coreRead(t, e, u.ID); got.RememberToken.V != "kept" || got.Password != u.Password || got.DeactivatedAt.Valid {
		t.Fatalf("a bare revocation changed more than the epoch: %+v", got)
	}
	coreRevoke(t, e, u.ID, auth.Revocation{CycleToken: true}, auth.Keep{})
	if got := coreRead(t, e, u.ID); got.RememberToken.V == "kept" || len(got.RememberToken.V) != 60 {
		t.Fatalf("cycled token = %q", got.RememberToken.V)
	}
}

func TestRevoke_DeactivationKeepsNothing(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	acting := coreSignIn(t, e, u)
	err := e.db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := e.svc.Revoke(tx.Context(), tx, u.ID, auth.Revocation{Deactivate: true}, auth.Keep{Session: acting})
		return err
	})
	if err == nil {
		t.Fatal("a deactivation kept the acting session")
	}
	if got := coreRead(t, e, u.ID); got.SessionEpoch != 0 || got.DeactivatedAt.Valid {
		t.Fatalf("a refused revocation wrote: %+v", got)
	}
}

// TestRevoke_KeepsOnlyTheUsersOwnSession: a kept session of another user
// is refused before anything is written, so a revocation can never move a
// session that its own user's revocation killed to a higher epoch.
func TestRevoke_KeepsOnlyTheUsersOwnSession(t *testing.T) {
	e := coreSetup(t)
	a := coreUser(t, e, "a@example.com", store.RoleMember)
	b := coreUser(t, e, "b@example.com", store.RoleMember)
	bSession := coreSignIn(t, e, b)
	coreRevoke(t, e, b.ID, everyDevice, auth.Keep{})
	for range 3 {
		coreRevoke(t, e, a.ID, everyDevice, auth.Keep{})
	}
	err := e.db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := e.svc.Revoke(tx.Context(), tx, a.ID, everyDevice, auth.Keep{Session: bSession})
		return err
	})
	if err == nil {
		t.Fatal("a revocation of one user kept another user's session")
	}
	if got := coreRead(t, e, a.ID); got.SessionEpoch != 3 {
		t.Fatalf("a refused revocation moved the epoch to %d", got.SessionEpoch)
	}
	if reloaded, ok := coreReload(t, e, bSession); !ok || reloaded.AuthEpoch != 0 || !auth.Stale(reloaded, coreRead(t, e, b.ID)) {
		t.Fatal("the other user's revoked session was revived")
	}
}

// TestRevoke_StaleKeptSessionStaysDead: a request that passed the
// user-active check before another revocation committed asks to keep its
// session. That session is stale, so the revocation is refused and writes
// nothing, and the session stays dead (D55).
func TestRevoke_StaleKeptSessionStaysDead(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	acting := coreSignIn(t, e, u)
	coreRevoke(t, e, u.ID, everyDevice, auth.Keep{})
	hash, err := e.svc.HashPassword(context.Background(), "attacker-password")
	if err != nil {
		t.Fatal(err)
	}
	err = e.db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := e.svc.Revoke(tx.Context(), tx, u.ID, auth.Revocation{Password: store.NewText(hash), CycleToken: true, DeleteDevices: true}, auth.Keep{Session: acting})
		return err
	})
	if !errors.Is(err, session.ErrEpochMoved) {
		t.Fatalf("keeping a stale session: %v, want ErrEpochMoved", err)
	}
	row := coreRead(t, e, u.ID)
	if row.SessionEpoch != 1 || row.Password != u.Password {
		t.Fatalf("a refused revocation wrote: epoch %d, password changed %v", row.SessionEpoch, row.Password != u.Password)
	}
	if reloaded, ok := coreReload(t, e, acting); !ok || reloaded.AuthEpoch != 0 || !auth.Stale(reloaded, row) {
		t.Fatal("the stale session was revived")
	}
}

func TestStale(t *testing.T) {
	sess := &session.Session{AuthEpoch: 3}
	for _, c := range []struct {
		name  string
		u     store.User
		stale bool
	}{
		{"same epoch", store.User{SessionEpoch: 3}, false},
		{"older user epoch", store.User{SessionEpoch: 2}, false},
		{"newer user epoch", store.User{SessionEpoch: 4}, true},
		{"deactivated", store.User{SessionEpoch: 3, DeactivatedAt: store.NewText("2026-03-01 12:00:00")}, true},
	} {
		if got := auth.Stale(sess, c.u); got != c.stale {
			t.Errorf("%s: Stale = %v, want %v", c.name, got, c.stale)
		}
	}
}
