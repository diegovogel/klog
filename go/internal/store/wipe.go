package store

import (
	"context"
	"errors"
	"fmt"
)

// The wipe of a demo reset and of nothing else: every row of every table but
// schema_versions, and the ids start at 1 again, as after migrate:fresh. A
// new table goes into this list, or TestWipe_LeavesNoRow fails.
const (
	wipeMediaSQL     = `DELETE FROM media`
	wipeUploadsSQL   = `DELETE FROM upload_sessions`
	wipeChildrenSQL  = `DELETE FROM children`
	wipeDevicesSQL   = `DELETE FROM two_factor_remembered_devices`
	wipeInvitesSQL   = `DELETE FROM user_invites`
	wipeSettingsSQL  = `DELETE FROM app_settings`
	wipeSessionsSQL  = `DELETE FROM sessions`
	wipeKVSQL        = `DELETE FROM kv`
	wipeJobsSQL      = `DELETE FROM jobs`
	wipeUsersSQL     = `DELETE FROM users`
	wipeSequencesSQL = `DELETE FROM sqlite_sequence`
)

func wipeTable(ctx context.Context, tx *Tx, query string) error {
	if _, err := tx.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("store: %s: %w", query, err)
	}
	return nil
}

// DeleteAllRecords empties the tables DeleteAllMemories leaves. The memories
// go first: they keep their users from being deleted.
func DeleteAllRecords(ctx context.Context, tx *Tx) error {
	return errors.Join(
		wipeTable(ctx, tx, wipeMediaSQL),
		wipeTable(ctx, tx, wipeUploadsSQL),
		wipeTable(ctx, tx, wipeChildrenSQL),
		wipeTable(ctx, tx, wipeDevicesSQL),
		wipeTable(ctx, tx, wipeInvitesSQL),
		wipeTable(ctx, tx, wipeSettingsSQL),
		wipeTable(ctx, tx, wipeSessionsSQL),
		wipeTable(ctx, tx, wipeKVSQL),
		wipeTable(ctx, tx, wipeJobsSQL),
		wipeTable(ctx, tx, wipeUsersSQL),
		wipeTable(ctx, tx, wipeSequencesSQL),
	)
}
