package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func setSetting(t *testing.T, db *store.DB, key string, value sql.Null[string], now time.Time) {
	t.Helper()
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		return store.SetSetting(context.Background(), tx, key, value, now)
	}); err != nil {
		t.Fatal(err)
	}
}

func some(s string) sql.Null[string] { return sql.Null[string]{V: s, Valid: true} }

func settingRows(t *testing.T, db *store.DB, key string) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM app_settings WHERE key = ?`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAppSettingModel_AppSetting_StoresAndRetrievesASettingValue(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	setSetting(t, db, "test_key", some("test_value"), storetest.Now)
	if v, ok, err := store.Setting(context.Background(), db.Read(), "test_key"); err != nil || !ok || v != "test_value" {
		t.Fatalf("Setting = %q, %v, %v", v, ok, err)
	}
}

func TestAppSettingModel_AppSetting_ReturnsDefaultWhenSettingDoesNotExist(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	if v, err := store.SettingOr(context.Background(), db.Read(), "nonexistent", "fallback"); err != nil || v != "fallback" {
		t.Fatalf("SettingOr = %q, %v", v, err)
	}
}

func TestAppSettingModel_AppSetting_ReturnsNullWhenSettingDoesNotExistAndNoDefaultGiven(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	if v, ok, err := store.Setting(context.Background(), db.Read(), "nonexistent"); err != nil || ok || v != "" {
		t.Fatalf("Setting = %q, %v, %v; want absent", v, ok, err)
	}
}

func TestAppSettingModel_AppSetting_OverwritesAnExistingSettingValue(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	setSetting(t, db, "overwrite_key", some("original"), storetest.Now)
	setSetting(t, db, "overwrite_key", some("updated"), storetest.Now)
	if v, _, _ := store.Setting(context.Background(), db.Read(), "overwrite_key"); v != "updated" {
		t.Fatalf("Setting = %q, want updated", v)
	}
	if n := settingRows(t, db, "overwrite_key"); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

func TestAppSettingModel_AppSetting_StoresNullAsAValue(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	setSetting(t, db, "nullable_key", sql.Null[string]{}, storetest.Now)
	if n := settingRows(t, db, "nullable_key"); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
	if v, err := store.SettingOr(context.Background(), db.Read(), "nullable_key", "default"); err != nil || v != "default" {
		t.Fatalf("SettingOr = %q, %v", v, err)
	}
}

// Eloquent's updateOrCreate saves nothing for an unchanged value, so
// updated_at moves only when the value does.
func TestSetSetting_TouchesUpdatedAtOnlyOnChange(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	updatedAt := func() (string, string) {
		var c, u string
		if err := db.Read().QueryRowContext(ctx, `SELECT created_at, updated_at FROM app_settings WHERE key = 'k'`).Scan(&c, &u); err != nil {
			t.Fatal(err)
		}
		return c, u
	}
	setSetting(t, db, "k", some("a"), storetest.Now)
	setSetting(t, db, "k", some("a"), storetest.Now.Add(time.Hour))
	if c, u := updatedAt(); c != "2026-01-15 12:00:00" || u != c {
		t.Fatalf("same value: created %s updated %s, want both unchanged", c, u)
	}
	setSetting(t, db, "k", some("b"), storetest.Now.Add(2*time.Hour))
	if c, u := updatedAt(); c != "2026-01-15 12:00:00" || u != "2026-01-15 14:00:00" {
		t.Fatalf("new value: created %s updated %s", c, u)
	}
	setSetting(t, db, "k", sql.Null[string]{}, storetest.Now.Add(3*time.Hour))
	if _, u := updatedAt(); u != "2026-01-15 15:00:00" {
		t.Fatalf("value to NULL: updated %s", u)
	}
}
