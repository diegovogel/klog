package importer

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/diegovogel/klog/internal/store"
)

// The Laravel source is read with these statements (architecture 14, step
// 3). Every text, date and datetime column is CAST to TEXT so the stored
// bytes come back unchanged: the driver would decode a datetime column into
// time.Time and database/sql would format it as RFC 3339. They read the
// Laravel schema, not Go's, so they live here and not in store (archtest
// exempts this package, which is deleted after cutover).
const (
	srcMigrationsSQL = `SELECT CAST(migration AS TEXT) FROM migrations ORDER BY id`
	srcUsersSQL      = `SELECT id, CAST(name AS TEXT), CAST(email AS TEXT), CAST(email_verified_at AS TEXT), CAST(password AS TEXT),
CAST(remember_token AS TEXT), CAST(created_at AS TEXT), CAST(updated_at AS TEXT), CAST(two_factor_method AS TEXT),
CAST(two_factor_secret AS TEXT), CAST(two_factor_recovery_codes AS TEXT), CAST(two_factor_confirmed_at AS TEXT),
CAST(role AS TEXT), CAST(deactivated_at AS TEXT), CAST(session_invalidated_at AS TEXT) FROM users ORDER BY id`
	srcInvitesSQL = `SELECT id, user_id, CAST(token AS TEXT), CAST(expires_at AS TEXT), CAST(accepted_at AS TEXT),
CAST(created_at AS TEXT), CAST(updated_at AS TEXT) FROM user_invites ORDER BY id`
	srcMemoriesSQL = `SELECT id, CAST(title AS TEXT), CAST(content AS TEXT), CAST(created_at AS TEXT), CAST(updated_at AS TEXT),
CAST(deleted_at AS TEXT), CAST(memory_date AS TEXT), user_id FROM memories ORDER BY id`
	srcMediaSQL = `SELECT id, CAST(mediable_type AS TEXT), mediable_id, CAST(filename AS TEXT), CAST(original_filename AS TEXT),
CAST(mime_type AS TEXT), size, CAST(path AS TEXT), CAST(type AS TEXT), CAST(metadata AS TEXT), "order",
CAST(created_at AS TEXT), CAST(updated_at AS TEXT), CAST(deleted_at AS TEXT), CAST(captured_at AS TEXT),
CAST(processing_status AS TEXT) FROM media ORDER BY id`
	srcClippingsSQL = `SELECT id, memory_id, CAST(url AS TEXT), CAST(created_at AS TEXT), CAST(updated_at AS TEXT),
CAST(deleted_at AS TEXT), CAST(title AS TEXT), CAST(content AS TEXT), fetch_attempts, screenshot_attempts
FROM web_clippings ORDER BY id`
	srcTagsSQL = `SELECT id, CAST(name AS TEXT), CAST(slug AS TEXT), CAST(created_at AS TEXT), CAST(updated_at AS TEXT),
CAST(deleted_at AS TEXT) FROM tags ORDER BY id`
	srcMemoryTagSQL = `SELECT id, memory_id, tag_id, CAST(created_at AS TEXT), CAST(updated_at AS TEXT) FROM memory_tag ORDER BY id`
	srcChildrenSQL  = `SELECT id, CAST(name AS TEXT), CAST(created_at AS TEXT), CAST(updated_at AS TEXT), CAST(deleted_at AS TEXT)
FROM children ORDER BY id`
	srcChildMemorySQL = `SELECT id, child_id, memory_id, CAST(created_at AS TEXT), CAST(updated_at AS TEXT) FROM child_memory ORDER BY id`
	srcUploadsSQL     = `SELECT CAST(id AS TEXT), user_id, CAST(original_filename AS TEXT), CAST(mime_type AS TEXT), total_size,
total_chunks, received_chunks, CAST(received_chunk_indices AS TEXT), CAST(path AS TEXT), CAST(completed_at AS TEXT),
CAST(created_at AS TEXT), CAST(updated_at AS TEXT) FROM upload_sessions ORDER BY id`
	srcSettingsSQL = `SELECT id, CAST(key AS TEXT), CAST(value AS TEXT), CAST(created_at AS TEXT), CAST(updated_at AS TEXT)
FROM app_settings ORDER BY id`
	srcSearchSQL = `SELECT rowid, CAST(title AS TEXT), CAST(content AS TEXT), CAST(tag_names AS TEXT), CAST(clipping_urls AS TEXT)
FROM memories_fts ORDER BY rowid`
	srcSequenceSQL = `SELECT CAST(name AS TEXT), seq FROM sqlite_sequence`
)

// srcCountSQL counts a source table; the names are constants.
var srcCountSQL = map[string]string{
	"users":                         `SELECT count(*) FROM users`,
	"user_invites":                  `SELECT count(*) FROM user_invites`,
	"two_factor_remembered_devices": `SELECT count(*) FROM two_factor_remembered_devices`,
	"memories":                      `SELECT count(*) FROM memories`,
	"media":                         `SELECT count(*) FROM media`,
	"web_clippings":                 `SELECT count(*) FROM web_clippings`,
	"tags":                          `SELECT count(*) FROM tags`,
	"memory_tag":                    `SELECT count(*) FROM memory_tag`,
	"children":                      `SELECT count(*) FROM children`,
	"child_memory":                  `SELECT count(*) FROM child_memory`,
	"upload_sessions":               `SELECT count(*) FROM upload_sessions`,
	"app_settings":                  `SELECT count(*) FROM app_settings`,
	"memories_fts":                  `SELECT count(*) FROM memories_fts`,
}

// eachRow runs query and calls scan for every row.
func eachRow(ctx context.Context, db *sql.DB, query string, scan func(*sql.Rows) error) error {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func readMigrations(ctx context.Context, db *sql.DB) ([]string, error) {
	var names []string
	err := eachRow(ctx, db, srcMigrationsSQL, func(r *sql.Rows) error {
		var n string
		if err := r.Scan(&n); err != nil {
			return err
		}
		names = append(names, n)
		return nil
	})
	return names, err
}

// checkMigrations refuses a source whose migrations are not exactly the
// ones Go's schema starts from: one Laravel has not run would never run
// (a data migration such as strip_attributes_from_web_clipping_content),
// and one Go does not know may have changed the schema.
func checkMigrations(have []string) error {
	seen := map[string]bool{}
	for _, m := range have {
		seen[m] = true
	}
	var missing, unknown []string
	for _, m := range store.LaravelMigrations {
		if !seen[m] {
			missing = append(missing, m)
		}
		delete(seen, m)
	}
	for _, m := range have {
		if seen[m] {
			unknown = append(unknown, m)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the Laravel database lacks migrations %v: run php artisan migrate there first", missing)
	}
	if len(unknown) > 0 {
		return fmt.Errorf("the Laravel database has migrations this klog does not know: %v", unknown)
	}
	return nil
}
