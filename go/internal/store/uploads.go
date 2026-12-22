package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/diegovogel/klog/internal/sanitize"
)

// The upload_sessions table (UploadController, UploadCleanupService,
// architecture 9.3). Writes take the session's keyed mutex in media.Uploads
// first where PHP takes the session's cache lock; these functions only run
// the statements.

const (
	// UploadSession::create: the given columns, the id HasUuids made and
	// both timestamps; received_chunks and received_chunk_indices keep
	// their column defaults (0 and '[]'), path and completed_at stay NULL.
	insertUploadSessionSQL = `INSERT INTO upload_sessions (id, user_id, original_filename, mime_type, total_size,
total_chunks, created_at, updated_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?7)`
	recordChunkSQL = `UPDATE upload_sessions SET received_chunks = ?1, received_chunk_indices = ?2, updated_at = ?3
WHERE id = ?4`
	completeUploadSessionSQL = `UPDATE upload_sessions SET mime_type = ?1, path = ?2, completed_at = ?3, updated_at = ?3
WHERE id = ?4`
	deleteUploadSessionSQL = `DELETE FROM upload_sessions WHERE id = ?`
	// The cancel's claim (D9): the row goes first, and only the request
	// that deleted it touches files.
	claimUploadSessionSQL = `DELETE FROM upload_sessions WHERE id = ? RETURNING path`
	// UploadCleanupService::run's query: both expired kinds in one walk by
	// id, as eachById pages it (id above the last one seen, chunks of
	// limit). An incomplete session expires by created_at, a completed one
	// 7 days after completed_at; both compare as stored text.
	expiredUploadsSQL = `SELECT id, user_id, original_filename, mime_type, total_size, total_chunks, received_chunks,
received_chunk_indices, path, completed_at, created_at, updated_at FROM upload_sessions
WHERE ((completed_at IS NULL AND created_at < ?1) OR (completed_at IS NOT NULL AND completed_at < ?2)) AND id > ?3
ORDER BY id LIMIT ?4`
	// The same test again in the delete, so a session that completed (or an
	// attach that took the row) since the walk read it is left alone.
	deleteExpiredUploadSQL = `DELETE FROM upload_sessions
WHERE id = ?3 AND ((completed_at IS NULL AND created_at < ?1) OR (completed_at IS NOT NULL AND completed_at < ?2))
RETURNING path`
)

// ErrNoUploadSession is a write to an upload session whose row is gone (a
// cancel or an attach deleted it). It wraps sql.ErrNoRows.
var ErrNoUploadSession = fmt.Errorf("store: no such upload session: %w", sql.ErrNoRows)

// uploadError is a failed statement on one upload session. Its text names the
// session, and the chunk when there is one, for the log. The mail leaves them
// out, so that one cause is one error mail (D143).
type uploadError struct {
	err     error
	session string
}

func (e *uploadError) Error() string { return e.err.Error() + " (upload session " + e.session + ")" }

func (e *uploadError) Unwrap() error { return e.err }

// Mailed is the form mail.ErrorHandler mails.
func (e *uploadError) Mailed() string { return e.err.Error() }

// forSession is err as an uploadError of session, and nil for nil.
func forSession(err error, session string) error {
	if err == nil {
		return nil
	}
	return &uploadError{err, session}
}

// NewUploadSession is what UploadController::init writes.
type NewUploadSession struct {
	ID               string // a UUID
	UserID           int64
	OriginalFilename string
	MimeType         string
	TotalSize        int64
	TotalChunks      int64
}

// CreateUploadSession inserts the row UploadSession::create writes.
func CreateUploadSession(ctx context.Context, tx *Tx, s NewUploadSession, now time.Time) error {
	if _, err := tx.ExecContext(ctx, insertUploadSessionSQL, s.ID, s.UserID, s.OriginalFilename, s.MimeType,
		s.TotalSize, s.TotalChunks, FormatTime(now)); err != nil {
		return fmt.Errorf("store: insert upload session: %w", err)
	}
	return nil
}

// UploadAssemblingKey is the kv marker the chunk that completes a session
// takes, so exactly one request assembles it. Assembly deletes it in the
// Write that completes the session, and RemoveChunkIndex when a failed one
// is reopened; otherwise (a set short of its size, a process that died) it
// expires.
func UploadAssemblingKey(id string) string { return "upload.assembling:" + id }

// uploadAssemblingTTL is how long the marker lives.
const uploadAssemblingTTL = 10 * time.Minute

// ChunkAdded is what AddChunkIndex did.
type ChunkAdded struct {
	Session  UploadSession // the row after the write
	Added    bool          // the index was not recorded before
	Assemble bool          // the set is complete and this call took the assembling marker
}

// AddChunkIndex records a stored part, as the body of
// UploadController::chunk's lock: the recorded indices are read as
// integers (D74: rows from before it hold strings, which PHP's intval
// reads), and an index not among them is appended and both columns and
// updated_at written; a recorded index writes nothing, as PHP's update runs
// only for a new one. When the session is then complete (received_chunks
// equal to total_chunks), the call adds the UploadAssemblingKey marker and
// reports Assemble when it was the one to add it. A row that is gone is
// ErrNoUploadSession.
func AddChunkIndex(ctx context.Context, tx *Tx, id string, index int64, now time.Time) (ChunkAdded, error) {
	s, ok, err := UploadSessionByRouteKey(ctx, tx, id)
	if err != nil {
		return ChunkAdded{}, err
	}
	if !ok {
		return ChunkAdded{}, ErrNoUploadSession
	}
	indices, err := ChunkIndices(s.ReceivedChunkIndices)
	if err != nil {
		return ChunkAdded{}, forSession(fmt.Errorf("store: upload session: %w", err), id)
	}
	var out ChunkAdded
	if !slices.Contains(indices, index) {
		indices = append(indices, index)
		list, err := json.Marshal(indices)
		if err != nil {
			return ChunkAdded{}, err
		}
		s.ReceivedChunks = int64(len(indices))
		s.ReceivedChunkIndices = string(list)
		s.UpdatedAt = NewText(FormatTime(now))
		if _, err := tx.ExecContext(ctx, recordChunkSQL, s.ReceivedChunks, s.ReceivedChunkIndices, s.UpdatedAt, id); err != nil {
			return ChunkAdded{}, forSession(fmt.Errorf("store: record an upload chunk: %w", err), fmt.Sprintf("%s, chunk %d", id, index))
		}
		out.Added = true
	}
	out.Session = s
	if s.ReceivedChunks == s.TotalChunks {
		if out.Assemble, err = AddKV(ctx, tx, UploadAssemblingKey(id), "1", now.Add(uploadAssemblingTTL), now); err != nil {
			return ChunkAdded{}, err
		}
	}
	return out, nil
}

// RemoveChunkIndex is takeBackChunk, for a chunk whose assembly failed
// (D146): the index leaves the session's recorded ones and the assembling
// marker goes, so the chunk is accepted again and assembles again. A row that
// is gone or completed stays as it is.
func RemoveChunkIndex(ctx context.Context, tx *Tx, id string, index int64, now time.Time) error {
	if err := DeleteKV(ctx, tx, UploadAssemblingKey(id)); err != nil {
		return err
	}
	s, ok, err := UploadSessionByRouteKey(ctx, tx, id)
	if err != nil || !ok || s.CompletedAt.Valid {
		return err
	}
	indices, err := ChunkIndices(s.ReceivedChunkIndices)
	if err != nil {
		return forSession(fmt.Errorf("store: upload session: %w", err), id)
	}
	indices = slices.DeleteFunc(indices, func(i int64) bool { return i == index })
	list, err := json.Marshal(indices)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, recordChunkSQL, int64(len(indices)), string(list), NewText(FormatTime(now)), id); err != nil {
		return forSession(fmt.Errorf("store: take back an upload chunk: %w", err), fmt.Sprintf("%s, chunk %d", id, index))
	}
	return nil
}

// ChunkIndices reads received_chunk_indices as
// array_map('intval', $session->received_chunk_indices) does: Laravel's
// json cast decodes the list, and each entry becomes PHP's (int) of it.
// Entries are kept in order, duplicates included (count() counts them).
func ChunkIndices(raw string) ([]int64, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal([]byte(raw), &entries); err != nil || entries == nil {
		// null decodes to no list; PHP's array_map then throws.
		return nil, fmt.Errorf("received_chunk_indices %q is not a JSON list (%v)", raw, err)
	}
	out := make([]int64, 0, len(entries))
	for _, e := range entries {
		out = append(out, phpIntOfJSON(e))
	}
	return out, nil
}

// phpIntOfJSON is (int) of what json_decode($raw, true) gives for one
// entry: a number truncated toward zero, a string by sanitize.PHPInt, true
// 1, false and null 0, an array 0 when empty and 1 otherwise. A number
// past int64 saturates where PHP's float cast wraps; stored indices are
// 0 to total-1, so that never shows.
func phpIntOfJSON(raw json.RawMessage) int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return 0
	}
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0
		}
		return sanitize.PHPInt(s)
	case 't':
		return 1
	case 'f', 'n':
		return 0
	case '[':
		var a []json.RawMessage
		if json.Unmarshal(raw, &a) != nil || len(a) == 0 {
			return 0
		}
		return 1
	case '{':
		var o map[string]json.RawMessage
		if json.Unmarshal(raw, &o) != nil || len(o) == 0 {
			return 0
		}
		return 1
	}
	return sanitize.PHPInt(string(raw))
}

// CompleteUploadSession is assembly's update: the type the contents show,
// the assembled file's path (relative to data/media), completed_at and
// updated_at. It reports whether the row was still there.
func CompleteUploadSession(ctx context.Context, tx *Tx, id, mimeType, path string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, completeUploadSessionSQL, mimeType, path, FormatTime(now), id)
	ok, err := affectedOne("complete upload session", res, err)
	return ok, forSession(err, id)
}

// DeleteUploadSession deletes the row: an attach claiming its file (D9) or
// an assembly whose contents are no supported format. It reports whether
// the row was there.
func DeleteUploadSession(ctx context.Context, tx *Tx, id string) (bool, error) {
	res, err := tx.ExecContext(ctx, deleteUploadSessionSQL, id)
	ok, err := affectedOne("remove upload session", res, err)
	return ok, forSession(err, id)
}

// ClaimUploadSessionForCancel deletes the row and returns its path (NULL
// before assembly). ok is false when the row was already gone, so the
// cancel must touch no file (D9).
func ClaimUploadSessionForCancel(ctx context.Context, tx *Tx, id string) (path Text, ok bool, err error) {
	err = tx.QueryRowContext(ctx, claimUploadSessionSQL, id).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return Text{}, false, nil
	}
	if err != nil {
		return Text{}, false, forSession(fmt.Errorf("store: cancel upload session: %w", err), id)
	}
	return path, true, nil
}

// UploadExpiry is when upload sessions expire (UploadCleanupService::run):
// an incomplete one created before IncompleteBefore (now less the session
// TTL), a completed one completed before CompletedBefore (now less 7 days).
type UploadExpiry struct {
	IncompleteBefore, CompletedBefore time.Time
}

// ExpiredUploads returns up to limit expired sessions whose id sorts after
// afterID ("" for the first page), in id order, as eachById walks them.
func ExpiredUploads(ctx context.Context, q Querier, e UploadExpiry, afterID string, limit int) ([]UploadSession, error) {
	return queryRows(ctx, q, "expired upload sessions", expiredUploadsSQL, scanUploadSession,
		FormatTime(e.IncompleteBefore), FormatTime(e.CompletedBefore), afterID, limit)
}

// DeleteExpiredUpload deletes the session when it is still expired by e,
// and returns its path. ok is false when the row is gone or no longer
// expired (it completed, or an attach took it, since it was listed), so the
// cleanup touches no file of it.
func DeleteExpiredUpload(ctx context.Context, tx *Tx, id string, e UploadExpiry) (path Text, ok bool, err error) {
	err = tx.QueryRowContext(ctx, deleteExpiredUploadSQL, FormatTime(e.IncompleteBefore), FormatTime(e.CompletedBefore), id).
		Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return Text{}, false, nil
	}
	if err != nil {
		return Text{}, false, forSession(fmt.Errorf("store: delete expired upload session: %w", err), id)
	}
	return path, true, nil
}

func scanUploadSession(r rowScanner) (UploadSession, error) {
	var u UploadSession
	err := r.Scan(&u.ID, &u.UserID, &u.OriginalFilename, &u.MimeType, &u.TotalSize, &u.TotalChunks, &u.ReceivedChunks,
		&u.ReceivedChunkIndices, &u.Path, &u.CompletedAt, &u.CreatedAt, &u.UpdatedAt)
	return u, err
}

// affectedOne reports whether an update or delete by id touched its row.
func affectedOne(what string, res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("store: %s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
