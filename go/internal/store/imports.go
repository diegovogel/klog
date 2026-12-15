package store

import (
	"context"
	"fmt"
)

// Inserts used by `klog import-laravel` (architecture 14, step 4): every
// column, ids unchanged. They exist only for the importer and go with it
// after cutover.

const (
	importUserSQL = `INSERT INTO users (id, name, email, email_verified_at, password, remember_token, created_at, updated_at,
two_factor_method, two_factor_secret, two_factor_recovery_codes, two_factor_confirmed_at, role, deactivated_at, session_invalidated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	importUserInviteSQL = `INSERT INTO user_invites (id, user_id, token, expires_at, accepted_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`
	importMemorySQL = `INSERT INTO memories (id, title, content, created_at, updated_at, deleted_at, memory_date, user_id)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	importMediaSQL = `INSERT INTO media (id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type,
metadata, "order", created_at, updated_at, deleted_at, captured_at, processing_status)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	importWebClippingSQL = `INSERT INTO web_clippings (id, memory_id, url, created_at, updated_at, deleted_at, title, content,
fetch_attempts, screenshot_attempts) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	importTagSQL         = `INSERT INTO tags (id, name, slug, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, ?, ?)`
	importMemoryTagSQL   = `INSERT INTO memory_tag (id, memory_id, tag_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`
	importChildSQL       = `INSERT INTO children (id, name, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, ?)`
	importChildMemorySQL = `INSERT INTO child_memory (id, child_id, memory_id, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`
	importUploadSQL      = `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size, total_chunks,
received_chunks, received_chunk_indices, path, completed_at, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	importAppSettingSQL = `INSERT INTO app_settings (id, key, value, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`
	importSearchRowSQL  = `INSERT INTO memories_fts (rowid, title, content, tag_names, clipping_urls) VALUES (?, ?, ?, ?, ?)`
	// AUTOINCREMENT never reuses an id, including ids of rows Laravel deleted:
	// the sequence is raised to Laravel's value, never lowered.
	importSequenceSQL = `INSERT INTO sqlite_sequence (name, seq) SELECT ?1, ?2
WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = ?1)`
	raiseSequenceSQL = `UPDATE sqlite_sequence SET seq = ?2 WHERE name = ?1 AND seq < ?2`
)

func execImport(ctx context.Context, tx *Tx, what string, query string, args ...any) error {
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("store: import %s: %w", what, err)
	}
	return nil
}

func ImportUser(ctx context.Context, tx *Tx, u User) error {
	return execImport(ctx, tx, fmt.Sprintf("user %d", u.ID), importUserSQL, u.ID, u.Name, u.Email, u.EmailVerifiedAt,
		u.Password, u.RememberToken, u.CreatedAt, u.UpdatedAt, u.TwoFactorMethod, u.TwoFactorSecret,
		u.TwoFactorRecoveryCodes, u.TwoFactorConfirmedAt, string(u.Role), u.DeactivatedAt, u.SessionInvalidatedAt)
}

func ImportUserInvite(ctx context.Context, tx *Tx, i UserInvite) error {
	return execImport(ctx, tx, fmt.Sprintf("invite %d", i.ID), importUserInviteSQL, i.ID, i.UserID, i.Token, i.ExpiresAt,
		i.AcceptedAt, i.CreatedAt, i.UpdatedAt)
}

func ImportMemory(ctx context.Context, tx *Tx, m Memory) error {
	return execImport(ctx, tx, fmt.Sprintf("memory %d", m.ID), importMemorySQL, m.ID, m.Title, m.Content, m.CreatedAt,
		m.UpdatedAt, m.DeletedAt, m.MemoryDate, m.UserID)
}

func ImportMedia(ctx context.Context, tx *Tx, m Media) error {
	return execImport(ctx, tx, fmt.Sprintf("media %d", m.ID), importMediaSQL, m.ID, string(m.MediableType), m.MediableID,
		m.Filename, m.OriginalFilename, m.MimeType, m.Size, m.Path, string(m.Type), m.Metadata, m.Order, m.CreatedAt,
		m.UpdatedAt, m.DeletedAt, m.CapturedAt, string(m.ProcessingStatus))
}

func ImportWebClipping(ctx context.Context, tx *Tx, c WebClipping) error {
	return execImport(ctx, tx, fmt.Sprintf("web clipping %d", c.ID), importWebClippingSQL, c.ID, c.MemoryID, c.URL,
		c.CreatedAt, c.UpdatedAt, c.DeletedAt, c.Title, c.Content, c.FetchAttempts, c.ScreenshotAttempts)
}

func ImportTag(ctx context.Context, tx *Tx, t Tag) error {
	return execImport(ctx, tx, fmt.Sprintf("tag %d", t.ID), importTagSQL, t.ID, t.Name, t.Slug, t.CreatedAt, t.UpdatedAt, t.DeletedAt)
}

func ImportMemoryTag(ctx context.Context, tx *Tx, p Pivot) error {
	return execImport(ctx, tx, fmt.Sprintf("memory_tag %d", p.ID), importMemoryTagSQL, p.ID, p.MemoryID, p.OtherID,
		p.CreatedAt, p.UpdatedAt)
}

func ImportChild(ctx context.Context, tx *Tx, c Child) error {
	return execImport(ctx, tx, fmt.Sprintf("child %d", c.ID), importChildSQL, c.ID, c.Name, c.CreatedAt, c.UpdatedAt, c.DeletedAt)
}

func ImportChildMemory(ctx context.Context, tx *Tx, p Pivot) error {
	return execImport(ctx, tx, fmt.Sprintf("child_memory %d", p.ID), importChildMemorySQL, p.ID, p.OtherID, p.MemoryID,
		p.CreatedAt, p.UpdatedAt)
}

func ImportUploadSession(ctx context.Context, tx *Tx, u UploadSession) error {
	return execImport(ctx, tx, "upload session "+u.ID, importUploadSQL, u.ID, u.UserID, u.OriginalFilename, u.MimeType,
		u.TotalSize, u.TotalChunks, u.ReceivedChunks, u.ReceivedChunkIndices, u.Path, u.CompletedAt, u.CreatedAt, u.UpdatedAt)
}

func ImportAppSetting(ctx context.Context, tx *Tx, s AppSetting) error {
	return execImport(ctx, tx, "setting "+s.Key, importAppSettingSQL, s.ID, s.Key, s.Value, s.CreatedAt, s.UpdatedAt)
}

func ImportSearchRow(ctx context.Context, tx *Tx, r SearchRow) error {
	return execImport(ctx, tx, fmt.Sprintf("search row %d", r.MemoryID), importSearchRowSQL, r.MemoryID, r.Title, r.Content,
		r.TagNames, r.ClippingURLs)
}

// ImportSequence raises the AUTOINCREMENT sequence of table to at least seq.
func ImportSequence(ctx context.Context, tx *Tx, table string, seq int64) error {
	if err := execImport(ctx, tx, "sequence "+table, importSequenceSQL, table, seq); err != nil {
		return err
	}
	return execImport(ctx, tx, "sequence "+table, raiseSequenceSQL, table, seq)
}

// Tables are the domain tables in an order that satisfies the foreign keys.
var Tables = []string{
	"users", "user_invites", "two_factor_remembered_devices", "memories", "media", "web_clippings", "tags",
	"memory_tag", "children", "child_memory", "upload_sessions", "app_settings",
}

// Row counts of the domain tables, soft-deleted rows included.
const (
	countUsersSQL                      = `SELECT count(*) FROM users`
	countUserInvitesSQL                = `SELECT count(*) FROM user_invites`
	countTwoFactorRememberedDevicesSQL = `SELECT count(*) FROM two_factor_remembered_devices`
	countMemoriesWithTrashedSQL        = `SELECT count(*) FROM memories`
	countMediaWithTrashedSQL           = `SELECT count(*) FROM media`
	countWebClippingsWithTrashedSQL    = `SELECT count(*) FROM web_clippings`
	countTagsWithTrashedSQL            = `SELECT count(*) FROM tags`
	countMemoryTagSQL                  = `SELECT count(*) FROM memory_tag`
	countChildrenWithTrashedSQL        = `SELECT count(*) FROM children`
	countChildMemorySQL                = `SELECT count(*) FROM child_memory`
	countUploadSessionsSQL             = `SELECT count(*) FROM upload_sessions`
	countAppSettingsSQL                = `SELECT count(*) FROM app_settings`
	countMemoriesFtsSQL                = `SELECT count(*) FROM memories_fts`
)

// countSQL picks the count statement of one table; the table names are
// constants, so no identifier is ever built from input.
func countSQL(table string) (string, error) {
	switch table {
	case "users":
		return countUsersSQL, nil
	case "user_invites":
		return countUserInvitesSQL, nil
	case "two_factor_remembered_devices":
		return countTwoFactorRememberedDevicesSQL, nil
	case "memories":
		return countMemoriesWithTrashedSQL, nil
	case "media":
		return countMediaWithTrashedSQL, nil
	case "web_clippings":
		return countWebClippingsWithTrashedSQL, nil
	case "tags":
		return countTagsWithTrashedSQL, nil
	case "memory_tag":
		return countMemoryTagSQL, nil
	case "children":
		return countChildrenWithTrashedSQL, nil
	case "child_memory":
		return countChildMemorySQL, nil
	case "upload_sessions":
		return countUploadSessionsSQL, nil
	case "app_settings":
		return countAppSettingsSQL, nil
	case "memories_fts":
		return countMemoriesFtsSQL, nil
	}
	return "", fmt.Errorf("store: no count for table %q", table)
}

// CountRows counts the rows of one domain table (or memories_fts),
// soft-deleted rows included.
func CountRows(ctx context.Context, q Querier, table string) (int64, error) {
	query, err := countSQL(table)
	if err != nil {
		return 0, err
	}
	var n int64
	if err := q.QueryRowContext(ctx, query).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count %s: %w", table, err)
	}
	return n, nil
}

// EmptyDomain reports whether every domain table is empty (the importer
// refuses a target that is not).
func EmptyDomain(ctx context.Context, q Querier) (bool, error) {
	for _, t := range Tables {
		n, err := CountRows(ctx, q, t)
		if err != nil {
			return false, err
		}
		if n > 0 {
			return false, nil
		}
	}
	return true, nil
}
