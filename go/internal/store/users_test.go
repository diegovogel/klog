package store_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

// seedUser inserts a user with every column set.
func seedUser(t *testing.T, db *store.DB, id int64, email string, role store.UserRole) store.User {
	t.Helper()
	u := store.User{
		ID: id, Name: "User " + email, Email: email, Password: "$2y$04$hash",
		EmailVerifiedAt: store.NewText("2026-01-01 00:00:00"), RememberToken: store.NewText("remember"),
		CreatedAt: store.NewText("2026-01-02 00:00:00"), UpdatedAt: store.NewText("2026-01-03 00:00:00"),
		TwoFactorMethod: store.NewText("email"), TwoFactorSecret: store.NewText("k1:secret"),
		TwoFactorRecoveryCodes: store.NewText("k1:codes"), TwoFactorConfirmedAt: store.NewText("2026-01-04 00:00:00"),
		Role: role, DeactivatedAt: store.NewText("2026-01-05 00:00:00"), SessionInvalidatedAt: store.NewText("2026-01-06 00:00:00"),
		SessionEpoch: 7,
	}
	if err := db.Write(context.Background(), func(tx *store.Tx) error { return store.ImportUser(context.Background(), tx, u) }); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestUsers_ByID(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	want := seedUser(t, db, 7, "a@example.com", store.RoleAdmin)
	got, ok, err := store.UserByID(context.Background(), db.Read(), 7)
	if err != nil || !ok || got != want {
		t.Fatalf("UserByID = %+v, %v, %v\nwant %+v", got, ok, err, want)
	}
	if _, ok, err := store.UserByID(context.Background(), db.Read(), 8); ok || err != nil {
		t.Fatalf("missing user: %v, %v", ok, err)
	}
}

func TestUsers_ByEmailIsExact(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	seedUser(t, db, 1, "Mixed@Example.com", store.RoleMember)
	ctx := context.Background()
	if u, ok, err := store.UserByEmail(ctx, db.Read(), "Mixed@Example.com"); err != nil || !ok || u.ID != 1 || u.Role != store.RoleMember {
		t.Fatalf("exact email: %+v, %v, %v", u, ok, err)
	}
	// SQLite's BINARY collation, as Eloquent's where('email', ...) on SQLite.
	for _, e := range []string{"mixed@example.com", "Mixed@Example.com ", ""} {
		if _, ok, err := store.UserByEmail(ctx, db.Read(), e); ok || err != nil {
			t.Errorf("UserByEmail(%q) found a user (%v)", e, err)
		}
	}
}

func TestUsers_UnknownRoleIsAnError(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	seedUser(t, db, 1, "a@example.com", store.RoleMember)
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE users SET role = 'owner'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.UserByID(context.Background(), db.Read(), 1); err == nil {
		t.Fatal("an unknown stored role read without an error")
	}
}
