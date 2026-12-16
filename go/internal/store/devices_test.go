package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func insertDevice(t *testing.T, db *store.DB, userID int64, hash string, expires time.Time) {
	t.Helper()
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		return store.InsertDevice(ctx, tx, userID, hash, expires, writeNow)
	})
}

func deviceHashes(t *testing.T, db *store.DB, userID int64) map[string]bool {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), `SELECT token_hash FROM two_factor_remembered_devices WHERE user_id = ?`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		out[h] = true
	}
	return out
}

func TestStore_DeviceLookupIsScopedAndLive(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	a := insertUser(t, db, "a@example.com", "", writeNow)
	b := insertUser(t, db, "b@example.com", "", writeNow)
	expires := writeNow.Add(24 * time.Hour)
	insertDevice(t, db, a.ID, "live", expires)

	d, ok, err := store.DeviceByHash(ctx, db.Read(), a.ID, "live", writeNow)
	stamp := store.NewText(store.FormatTime(writeNow))
	want := store.Device{ID: d.ID, UserID: a.ID, TokenHash: "live", ExpiresAt: store.FormatTime(expires), CreatedAt: stamp, UpdatedAt: stamp}
	if err != nil || !ok || d != want {
		t.Fatalf("live device: %+v, %v, %v", d, ok, err)
	}
	if _, ok, err := store.DeviceByHash(ctx, db.Read(), b.ID, "live", writeNow); ok || err != nil {
		t.Fatalf("another user's device was found: %v, %v", ok, err)
	}
	// expires_at > now: a device expiring exactly now is gone.
	if _, ok, err := store.DeviceByHash(ctx, db.Read(), a.ID, "live", expires); ok || err != nil {
		t.Fatalf("a device at its expiry was found: %v, %v", ok, err)
	}

	later := writeNow.Add(time.Hour)
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.TouchDevice(ctx, tx, d.ID, later) })
	d, _, _ = store.DeviceByHash(ctx, db.Read(), a.ID, "live", writeNow)
	if l := store.NewText(store.FormatTime(later)); d.LastUsedAt != l || d.UpdatedAt != l || d.CreatedAt != stamp {
		t.Fatalf("touched device: %+v", d)
	}
}

func TestStore_DeleteUserDevicesSparesOnlyTheExcepted(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	a := insertUser(t, db, "a@example.com", "", writeNow)
	b := insertUser(t, db, "b@example.com", "", writeNow)
	expires := writeNow.Add(24 * time.Hour)
	for _, h := range []string{"a1", "a2", "a3"} {
		insertDevice(t, db, a.ID, h, expires)
	}
	insertDevice(t, db, b.ID, "b1", expires)

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.DeleteUserDevices(ctx, tx, a.ID, "a2") })
	if got := deviceHashes(t, db, a.ID); len(got) != 1 || !got["a2"] {
		t.Fatalf("after deleting all but a2: %v", got)
	}
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.DeleteUserDevices(ctx, tx, a.ID, "") })
	if got := deviceHashes(t, db, a.ID); len(got) != 0 {
		t.Fatalf("after deleting all: %v", got)
	}
	if got := deviceHashes(t, db, b.ID); !got["b1"] {
		t.Fatalf("another user's device went: %v", got)
	}
}

func TestStore_DeleteExpiredDevices(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	a := insertUser(t, db, "a@example.com", "", writeNow)
	insertDevice(t, db, a.ID, "past", writeNow.Add(-time.Second))
	insertDevice(t, db, a.ID, "now", writeNow)
	insertDevice(t, db, a.ID, "future", writeNow.Add(time.Second))
	var n int64
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		n, err = store.DeleteExpiredDevices(ctx, tx, writeNow)
		return err
	})
	if got := deviceHashes(t, db, a.ID); n != 2 || len(got) != 1 || !got["future"] {
		t.Fatalf("pruned %d, left %v; want 2 pruned (expires_at <= now)", n, got)
	}
}
