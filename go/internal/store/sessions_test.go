package store_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func writeTx(t *testing.T, db *store.DB, fn func(ctx context.Context, tx *store.Tx) error) {
	t.Helper()
	ctx := context.Background()
	if err := db.Write(ctx, func(tx *store.Tx) error { return fn(ctx, tx) }); err != nil {
		t.Fatal(err)
	}
}

func sessionRow(t *testing.T, db *store.DB, hash []byte) (store.SessionRow, bool) {
	t.Helper()
	r, ok, err := store.SessionByHash(context.Background(), db.Read(), hash)
	if err != nil {
		t.Fatal(err)
	}
	return r, ok
}

func TestSessions_InsertReadUpdateDelete(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	seedUser(t, db, 1, "a@example.com", store.RoleMember)
	row := store.SessionRow{IDHash: []byte("hash-1"), UserID: store.Int{V: 1, Valid: true}, AuthEpoch: 4, TwoFactorOK: false,
		CSRFToken: "token", Data: `{"a":1}`, CreatedAt: 100, LastSeenAt: 100}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.InsertSession(ctx, tx, row) })
	if got, ok := sessionRow(t, db, row.IDHash); !ok || string(got.IDHash) != "hash-1" || got.UserID != row.UserID ||
		got.AuthEpoch != 4 || got.CSRFToken != "token" || got.Data != `{"a":1}` || got.CreatedAt != 100 || got.LastSeenAt != 100 {
		t.Fatalf("read %+v, %v", got, ok)
	}

	// The update never writes user_id or auth_epoch, whatever the row says.
	upd := store.SessionRow{IDHash: row.IDHash, UserID: store.Int{}, AuthEpoch: 9, TwoFactorOK: true, CSRFToken: "token2",
		Data: `{}`, CreatedAt: 999, LastSeenAt: 200}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.UpdateSession(ctx, tx, upd) })
	got, _ := sessionRow(t, db, row.IDHash)
	if got.UserID != row.UserID || got.AuthEpoch != 4 || got.CreatedAt != 100 || !got.TwoFactorOK || got.CSRFToken != "token2" ||
		got.Data != `{}` || got.LastSeenAt != 200 {
		t.Fatalf("after update %+v", got)
	}

	// A passed challenge stays passed: a late save of a copy loaded before
	// the pass writes everything else but not two_factor_ok = 0 (D58).
	stale := upd
	stale.TwoFactorOK, stale.CSRFToken, stale.LastSeenAt = false, "token3", 300
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.UpdateSession(ctx, tx, stale) })
	if got, _ := sessionRow(t, db, row.IDHash); !got.TwoFactorOK || got.CSRFToken != "token3" || got.LastSeenAt != 300 {
		t.Fatalf("after a stale update %+v", got)
	}

	// An update of a row that is gone does not bring it back.
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.DeleteSession(ctx, tx, row.IDHash) })
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.UpdateSession(ctx, tx, upd) })
	if _, ok := sessionRow(t, db, row.IDHash); ok {
		t.Fatal("UpdateSession recreated a deleted row")
	}
}

func TestSessions_DeleteUserSessionsAndExpired(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	seedUser(t, db, 1, "a@example.com", store.RoleMember)
	seedUser(t, db, 2, "b@example.com", store.RoleMember)
	rows := []store.SessionRow{
		{IDHash: []byte("u1-a"), UserID: store.Int{V: 1, Valid: true}, CSRFToken: "t", Data: "{}", CreatedAt: 10, LastSeenAt: 50},
		{IDHash: []byte("u1-b"), UserID: store.Int{V: 1, Valid: true}, CSRFToken: "t", Data: "{}", CreatedAt: 10, LastSeenAt: 500},
		{IDHash: []byte("u2"), UserID: store.Int{V: 2, Valid: true}, CSRFToken: "t", Data: "{}", CreatedAt: 10, LastSeenAt: 100},
		{IDHash: []byte("guest"), CSRFToken: "t", Data: "{}", CreatedAt: 10, LastSeenAt: 101},
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		for _, r := range rows {
			if err := store.InsertSession(ctx, tx, r); err != nil {
				return err
			}
		}
		return store.DeleteUserSessions(ctx, tx, 1)
	})
	for _, h := range []string{"u1-a", "u1-b"} {
		if _, ok := sessionRow(t, db, []byte(h)); ok {
			t.Errorf("%s survived DeleteUserSessions", h)
		}
	}
	// DatabaseSessionHandler::gc deletes last_activity <= the cutoff.
	var n int64
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		n, err = store.DeleteExpiredSessions(ctx, tx, 100)
		return err
	})
	if n != 1 {
		t.Fatalf("deleted %d expired sessions, want 1", n)
	}
	if _, ok := sessionRow(t, db, []byte("u2")); ok {
		t.Error("the session last seen at the cutoff survived")
	}
	if _, ok := sessionRow(t, db, []byte("guest")); !ok {
		t.Error("the session last seen after the cutoff was deleted")
	}
}
