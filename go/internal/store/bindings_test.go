package store_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func TestBindings_Memory(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	seedUser(t, db, 1, "a@example.com", store.RoleMember)
	live := store.Memory{ID: 5, Title: store.NewText("Live"), Content: store.NewText("<p>x</p>"), CreatedAt: store.NewText("2026-01-01 00:00:00"),
		UpdatedAt: store.NewText("2026-01-01 00:00:00"), MemoryDate: store.NewText("2026-01-01 00:00:00"), UserID: 1}
	trashed := store.Memory{ID: 6, DeletedAt: store.NewText("2026-01-02 00:00:00"), UserID: 1}
	if err := db.Write(ctx, func(tx *store.Tx) error {
		if err := store.ImportMemory(ctx, tx, live); err != nil {
			return err
		}
		return store.ImportMemory(ctx, tx, trashed)
	}); err != nil {
		t.Fatal(err)
	}
	if m, ok, err := store.MemoryByRouteKey(ctx, db.Read(), "5"); err != nil || !ok || m != live {
		t.Fatalf("MemoryByRouteKey(5) = %+v, %v, %v", m, ok, err)
	}
	// A trashed memory, a missing one and keys SQLite does not read as a
	// number are 404s, as Laravel's binding with SoftDeletes.
	for _, key := range []string{"6", "7", "", "abc", "5abc", "-5", "5\x00", "5\x00abc"} {
		if _, ok, err := store.MemoryByRouteKey(ctx, db.Read(), key); ok || err != nil {
			t.Errorf("MemoryByRouteKey(%q) bound (%v)", key, err)
		}
	}
}

func TestBindings_User(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	want := seedUser(t, db, 3, "a@example.com", store.RoleAdmin)
	if u, ok, err := store.UserByRouteKey(ctx, db.Read(), "3"); err != nil || !ok || u != want {
		t.Fatalf("UserByRouteKey(3) = %+v, %v, %v", u, ok, err)
	}
	for _, key := range []string{"4", "", "three", "3x", "3\x00", "3\x00x", "3 \x00"} {
		if _, ok, err := store.UserByRouteKey(ctx, db.Read(), key); ok || err != nil {
			t.Errorf("UserByRouteKey(%q) bound (%v)", key, err)
		}
	}
}

func TestBindings_UploadSession(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	seedUser(t, db, 1, "a@example.com", store.RoleMember)
	id := "019b2f3e-8f00-7abc-8def-0123456789ab"
	want := store.UploadSession{ID: id, UserID: 1, OriginalFilename: "a.jpg", MimeType: "image/jpeg", TotalSize: 10,
		TotalChunks: 2, ReceivedChunks: 1, ReceivedChunkIndices: "[0]", CreatedAt: store.NewText("2026-01-01 00:00:00"),
		UpdatedAt: store.NewText("2026-01-01 00:00:00")}
	if err := db.Write(ctx, func(tx *store.Tx) error { return store.ImportUploadSession(ctx, tx, want) }); err != nil {
		t.Fatal(err)
	}
	if u, ok, err := store.UploadSessionByRouteKey(ctx, db.Read(), id); err != nil || !ok || u != want {
		t.Fatalf("UploadSessionByRouteKey = %+v, %v, %v", u, ok, err)
	}
	// Str::isUuid refuses the key before any query; an upper-case UUID is
	// valid but the stored id is lower case, so it matches nothing.
	for _, key := range []string{"019b2f3e-8f00-7abc-8def-0123456789AB", "019b2f3e8f007abc8def0123456789ab", "x", "",
		id + "\n", "019b2f3e-8f00-7abc-8def-0123456789ac"} {
		if _, ok, err := store.UploadSessionByRouteKey(ctx, db.Read(), key); ok || err != nil {
			t.Errorf("UploadSessionByRouteKey(%q) bound (%v)", key, err)
		}
	}
}
