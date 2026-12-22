package store_test

import (
	"context"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// One row for every table of the schema.
var wipeRows = map[string]string{
	"users":                         `INSERT INTO users (id, name, email, password) VALUES (7, 'n', 'e@example.test', 'p')`,
	"user_invites":                  `INSERT INTO user_invites (user_id, token, expires_at) VALUES (7, 't', 'x')`,
	"two_factor_remembered_devices": `INSERT INTO two_factor_remembered_devices (user_id, token_hash, expires_at) VALUES (7, 'h', 'x')`,
	"memories":                      `INSERT INTO memories (id, user_id) VALUES (7, 7)`,
	"media": `INSERT INTO media (mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type)
VALUES ('memory', 7, 'f', 'o', 'image/jpeg', 1, 'p', 'image')`,
	"web_clippings":   `INSERT INTO web_clippings (memory_id, url) VALUES (7, 'u')`,
	"tags":            `INSERT INTO tags (id, name, slug) VALUES (7, 'n', 's')`,
	"memory_tag":      `INSERT INTO memory_tag (memory_id, tag_id) VALUES (7, 7)`,
	"children":        `INSERT INTO children (id, name) VALUES (7, 'c')`,
	"child_memory":    `INSERT INTO child_memory (child_id, memory_id) VALUES (7, 7)`,
	"upload_sessions": `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks) VALUES ('u', 7, 'o', 'image/jpeg', 1, 1)`,
	"app_settings":    `INSERT INTO app_settings (key, value) VALUES ('k', 'v')`,
	"memories_fts":    `INSERT INTO memories_fts (rowid, title) VALUES (7, 't')`,
	"sessions":        `INSERT INTO sessions (id_hash, csrf_token, created_at, last_seen_at) VALUES (x'00', 'c', 1, 1)`,
	"kv":              `INSERT INTO kv (key, value) VALUES ('k', 'v')`,
	"jobs":            `INSERT INTO jobs (kind, payload, state, max_attempts, run_after, created_at) VALUES ('k', '{}', 'queued', 1, 1, 1)`,
}

func TestWipe_LeavesNoRow(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	rows, err := a.Store.Read().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table'
AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name NOT LIKE 'memories\_fts\_%' ESCAPE '\' AND name <> 'schema_versions'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()

	count := func(query string) (n int) {
		t.Helper()
		if err := a.Store.Read().QueryRowContext(ctx, query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := a.Store.Write(ctx, func(tx *store.Tx) error {
		// In this order, which the foreign keys ask for.
		for _, table := range []string{"users", "user_invites", "two_factor_remembered_devices", "memories", "media",
			"web_clippings", "tags", "memory_tag", "children", "child_memory", "upload_sessions", "app_settings",
			"memories_fts", "sessions", "kv", "jobs"} {
			if _, err := tx.ExecContext(tx.Context(), wipeRows[table]); err != nil {
				t.Errorf("%s: %v", table, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if wipeRows[table] == "" || count(`SELECT count(*) FROM "`+table+`"`) == 0 {
			t.Errorf("no row in %s: add one here, and the table to the wipe", table)
		}
	}

	if err := a.Store.Write(ctx, func(tx *store.Tx) error {
		if err := store.DeleteAllMemories(ctx, tx); err != nil {
			return err
		}
		return store.DeleteAllRecords(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range append(tables, "sqlite_sequence") {
		if n := count(`SELECT count(*) FROM "` + table + `"`); n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
	if count(`SELECT count(*) FROM schema_versions`) == 0 {
		t.Error("the schema's version is gone")
	}
}
