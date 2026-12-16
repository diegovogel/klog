package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

var writeNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// insertUser creates a user through InsertUser and reads it back.
func insertUser(t *testing.T, db *store.DB, email string, role store.UserRole, now time.Time) store.User {
	t.Helper()
	ctx := context.Background()
	var id int64
	if err := db.Write(ctx, func(tx *store.Tx) error {
		var err error
		id, err = store.InsertUser(ctx, tx, store.NewUserRow{Name: "User " + email, Email: email, Password: "$2y$04$hash", Role: role}, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return readUser(t, db, id)
}

func readUser(t *testing.T, db *store.DB, id int64) store.User {
	t.Helper()
	u, ok, err := store.UserByID(context.Background(), db.Read(), id)
	if err != nil || !ok {
		t.Fatalf("user %d: %v, %v", id, ok, err)
	}
	return u
}

func TestUserRole_UserRole_DefaultsNewUsersToMember(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	if u.Role != store.RoleMember {
		t.Fatalf("role = %q, want member", u.Role)
	}
	stamp := store.NewText(store.FormatTime(writeNow))
	if u.CreatedAt != stamp || u.UpdatedAt != stamp || u.SessionEpoch != 0 || u.RememberToken.Valid || u.DeactivatedAt.Valid {
		t.Fatalf("new user = %+v", u)
	}
}

func TestUserRole_UserRole_CreatesAdminsViaTheFactoryState(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	if u := insertUser(t, db, "a@example.com", store.RoleAdmin, writeNow); u.Role != store.RoleAdmin {
		t.Fatalf("role = %q, want admin", u.Role)
	}
	err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.InsertUser(tx.Context(), tx, store.NewUserRow{Name: "x", Email: "b@example.com", Password: "h", Role: "owner"}, writeNow)
		return err
	})
	if err == nil {
		t.Fatal("an unknown role was inserted")
	}
}

func TestStore_InsertUserEmailIsUnique(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	insertUser(t, db, "a@example.com", "", writeNow)
	err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.InsertUser(tx.Context(), tx, store.NewUserRow{Name: "x", Email: "a@example.com", Password: "h"}, writeNow)
		return err
	})
	if !db.IsUnique(err) {
		t.Fatalf("second insert of one email: %v", err)
	}
}

// D51: the login's rehash matches the hash that was verified, so a password
// changed meanwhile is never overwritten (PHP's UPDATE is unguarded).
func TestStore_RehashGuardedByOldHash(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	later := writeNow.Add(time.Hour)
	var ok bool
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		ok, err = store.RehashPassword(ctx, tx, u.ID, "$2y$04$other", "$2y$12$new", later)
		return err
	})
	if got := readUser(t, db, u.ID); ok || got.Password != u.Password || got.UpdatedAt != u.UpdatedAt {
		t.Fatalf("a rehash against a hash the row no longer holds wrote: %v, %+v", ok, got)
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		ok, err = store.RehashPassword(ctx, tx, u.ID, u.Password, "$2y$12$new", later)
		return err
	})
	if got := readUser(t, db, u.ID); !ok || got.Password != "$2y$12$new" || got.UpdatedAt.V != store.FormatTime(later) {
		t.Fatalf("rehash: %v, %+v", ok, got)
	}
}

func TestStore_SetRememberTokenIfEmptyKeepsExisting(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	for i, stored := range []store.Text{{}, store.NewText(""), store.NewText("0"), store.NewText("kept-token")} {
		u := insertUser(t, db, fmt.Sprintf("user%d@example.com", i), "", writeNow)
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
			if !stored.Valid {
				return nil
			}
			return store.CycleRememberToken(ctx, tx, u.ID, stored.V)
		})
		var set bool
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
			set, err = store.SetRememberTokenIfEmpty(ctx, tx, u.ID, "fresh-token")
			return err
		})
		want, wantSet := "fresh-token", true
		if stored.V == "kept-token" {
			want, wantSet = "kept-token", false
		}
		row := readUser(t, db, u.ID)
		if set != wantSet || row.RememberToken != store.NewText(want) || row.UpdatedAt != u.UpdatedAt {
			t.Errorf("stored %+v: set %v, row %+v, want %q and updated_at unchanged", stored, set, row.RememberToken, want)
		}
	}
	var set bool
	err := db.Write(ctx, func(tx *store.Tx) (err error) {
		set, err = store.SetRememberTokenIfEmpty(tx.Context(), tx, 999, "t")
		return err
	})
	if err != nil || set {
		t.Fatalf("unknown user: set %v, %v", set, err)
	}
}

func TestStore_CycleRememberTokenLeavesUpdatedAt(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.CycleRememberToken(ctx, tx, u.ID, "cycled")
	})
	if got := readUser(t, db, u.ID); got.RememberToken.V != "cycled" || got.UpdatedAt != u.UpdatedAt {
		t.Fatalf("after cycling: %+v", got)
	}
	err := db.Write(context.Background(), func(tx *store.Tx) error { return store.CycleRememberToken(tx.Context(), tx, 999, "x") })
	if !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestStore_RevokeUser(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.CycleRememberToken(ctx, tx, u.ID, "token") })
	later := writeNow.Add(time.Minute)
	stamp := store.NewText(store.FormatTime(later))

	var epoch int64
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		epoch, err = store.RevokeUser(ctx, tx, u.ID, store.RevokeRow{}, later)
		return err
	})
	got := readUser(t, db, u.ID)
	if epoch != 1 || got.SessionEpoch != 1 || got.SessionInvalidatedAt != stamp || got.UpdatedAt != stamp ||
		got.Password != u.Password || got.RememberToken.V != "token" || got.DeactivatedAt.Valid {
		t.Fatalf("bare revocation: epoch %d, row %+v", epoch, got)
	}

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		epoch, err = store.RevokeUser(ctx, tx, u.ID, store.RevokeRow{Password: store.NewText("$2y$04$new"),
			RememberToken: store.NewText("new-token"), DeactivatedAt: stamp}, later)
		return err
	})
	got = readUser(t, db, u.ID)
	if epoch != 2 || got.SessionEpoch != 2 || got.Password != "$2y$04$new" || got.RememberToken.V != "new-token" || got.DeactivatedAt != stamp {
		t.Fatalf("full revocation: epoch %d, row %+v", epoch, got)
	}

	err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.RevokeUser(tx.Context(), tx, 999, store.RevokeRow{}, later)
		return err
	})
	if !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestStore_ReactivateAndRoleWriteOnlyAChange(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	later := writeNow.Add(time.Hour)

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.ReactivateUser(ctx, tx, u.ID, later) })
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.SetUserRole(ctx, tx, u.ID, store.RoleMember, later)
	})
	if got := readUser(t, db, u.ID); got != u {
		t.Fatalf("no-op writes changed the row: %+v", got)
	}

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.SetUserRole(ctx, tx, u.ID, store.RoleAdmin, later)
	})
	if got := readUser(t, db, u.ID); got.Role != store.RoleAdmin || got.UpdatedAt.V != store.FormatTime(later) {
		t.Fatalf("role change: %+v", got)
	}

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		_, err := store.RevokeUser(ctx, tx, u.ID, store.RevokeRow{DeactivatedAt: store.NewText(store.FormatTime(later))}, later)
		return err
	})
	evenLater := later.Add(time.Hour)
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.ReactivateUser(ctx, tx, u.ID, evenLater) })
	if got := readUser(t, db, u.ID); got.DeactivatedAt.Valid || got.UpdatedAt.V != store.FormatTime(evenLater) || got.SessionEpoch != 1 {
		t.Fatalf("reactivated: %+v", got)
	}
}

func TestStore_CountActiveAdmins(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	insertUser(t, db, "admin1@example.com", store.RoleAdmin, writeNow)
	off := insertUser(t, db, "admin2@example.com", store.RoleAdmin, writeNow)
	insertUser(t, db, "member@example.com", store.RoleMember, writeNow)
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		_, err := store.RevokeUser(ctx, tx, off.ID, store.RevokeRow{DeactivatedAt: store.NewText(store.FormatTime(writeNow))}, writeNow)
		return err
	})
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		n, err := store.CountActiveAdmins(ctx, tx)
		if err == nil && n != 1 {
			t.Errorf("active admins = %d, want 1", n)
		}
		return err
	})
}

func TestStore_AcceptInviteAndTwoFactorColumns(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	later := writeNow.Add(time.Hour)
	stamp := store.NewText(store.FormatTime(later))

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.AcceptInviteUser(ctx, tx, u.ID, "Jane", "$2y$04$chosen", later)
	})
	got := readUser(t, db, u.ID)
	if got.Name != "Jane" || got.Password != "$2y$04$chosen" || got.EmailVerifiedAt != stamp || got.UpdatedAt != stamp {
		t.Fatalf("accepted: %+v", got)
	}

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.EnableTwoFactor(ctx, tx, u.ID, store.TwoFactorAuthenticator, store.NewText("k1:secret"), store.NewText("k1:codes"), later)
	})
	got = readUser(t, db, u.ID)
	if got.TwoFactorMethod.V != "authenticator" || got.TwoFactorSecret.V != "k1:secret" || got.TwoFactorRecoveryCodes.V != "k1:codes" ||
		got.TwoFactorConfirmedAt != stamp {
		t.Fatalf("enabled: %+v", got)
	}
	// The email method's enable leaves a stored secret alone (a NULL secret).
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.EnableTwoFactor(ctx, tx, u.ID, store.TwoFactorEmail, store.Text{}, store.NewText("k1:codes2"), later)
	})
	if got = readUser(t, db, u.ID); got.TwoFactorSecret.V != "k1:secret" || got.TwoFactorMethod.V != "email" {
		t.Fatalf("enabled again: %+v", got)
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.SetRecoveryCodes(ctx, tx, u.ID, "k1:codes3", later)
	})
	if got = readUser(t, db, u.ID); got.TwoFactorRecoveryCodes.V != "k1:codes3" {
		t.Fatalf("recovery codes: %+v", got)
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.DisableTwoFactor(ctx, tx, u.ID, later) })
	got = readUser(t, db, u.ID)
	if got.TwoFactorMethod.Valid || got.TwoFactorSecret.Valid || got.TwoFactorRecoveryCodes.Valid || got.TwoFactorConfirmedAt.Valid {
		t.Fatalf("disabled: %+v", got)
	}
	err := db.Write(context.Background(), func(tx *store.Tx) error {
		return store.EnableTwoFactor(tx.Context(), tx, u.ID, "sms", store.Text{}, store.Text{}, later)
	})
	if err == nil {
		t.Fatal("an unknown method was written")
	}
	err = db.Write(context.Background(), func(tx *store.Tx) error { return store.DisableTwoFactor(tx.Context(), tx, 999, later) })
	if !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestStore_MemoryCountIncludesTrashed(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", "", writeNow)
	empty := insertUser(t, db, "b@example.com", "", writeNow)
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.ImportMemory(ctx, tx, store.Memory{ID: 1, UserID: u.ID, DeletedAt: store.NewText(store.FormatTime(writeNow))})
	})
	if n, err := store.UserMemoryCount(context.Background(), db.Read(), u.ID); err != nil || n != 1 {
		t.Fatalf("memory count with one trashed memory = %d, %v", n, err)
	}
	// The trashed memory still holds the RESTRICT key, which is why the
	// count includes it.
	if err := db.Write(context.Background(), func(tx *store.Tx) error { return store.DeleteUser(tx.Context(), tx, u.ID) }); err == nil {
		t.Fatal("deleted a user who has a trashed memory")
	}
	if n, err := store.UserMemoryCount(context.Background(), db.Read(), empty.ID); err != nil || n != 0 {
		t.Fatalf("memory count = %d, %v", n, err)
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.DeleteUser(ctx, tx, empty.ID) })
	if _, ok, err := store.UserByID(context.Background(), db.Read(), empty.ID); ok || err != nil {
		t.Fatalf("user still there: %v, %v", ok, err)
	}
}
