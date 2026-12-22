package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// NewMedia is what $memory->media()->create([...]) writes for a stored file
// or an attached upload (MediaStorageService). There is no disk: the Go
// schema dropped media.disk, which PHP always wrote as 'local'.
type NewMedia struct {
	MediableType     MediableType
	MediableID       int64
	Filename         string // the uuid, no extension
	OriginalFilename string
	MimeType         string
	Size             int64
	Path             string // relative to data/media, e.g. uploads/2026/12/<uuid>.jpg
	Type             MediaType
	Order            int64
	Status           ProcessingStatus // pending when media.NeedsOptimization, else complete
	CapturedAt       Text             // NULL for a stored file; only the seeders set it
}

// PHP inserts with the column's default status, complete, and then updates
// to pending in the same second when the file needs optimizing; the row it
// leaves is the one this writes at once. metadata stays NULL.
const insertMediaSQL = `INSERT INTO media (mediable_type, mediable_id, filename, original_filename, mime_type, size, path,
type, metadata, "order", processing_status, created_at, updated_at, captured_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, NULL, ?9, ?10, ?11, ?11, ?12)`

// AddMedia inserts a media row and returns its id. Media are not indexed,
// so nothing is reindexed.
func AddMedia(ctx context.Context, tx *Tx, m NewMedia, now time.Time) (int64, error) {
	switch m.MediableType {
	case MediableMemory, MediableWebClipping:
	default:
		return 0, fmt.Errorf("store: unknown mediable type %q", m.MediableType)
	}
	if _, err := ParseMediaType(string(m.Type)); err != nil {
		return 0, err
	}
	if _, err := ParseProcessingStatus(string(m.Status)); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, insertMediaSQL, string(m.MediableType), m.MediableID, m.Filename, m.OriginalFilename,
		m.MimeType, m.Size, m.Path, string(m.Type), m.Order, string(m.Status), FormatTime(now), m.CapturedAt)
	if err != nil {
		return 0, fmt.Errorf("store: insert media of %s %d: %w", m.MediableType, m.MediableID, err)
	}
	return res.LastInsertId()
}

const (
	mediaByIDSQL = `SELECT id, mediable_type, mediable_id, filename, original_filename, mime_type, size, path, type,
metadata, "order", created_at, updated_at, deleted_at, captured_at, processing_status FROM media
WHERE id = ? AND deleted_at IS NULL`
	// Eloquent's update saves only dirty attributes: a status already set
	// writes nothing, updated_at included. By id only, as save() is
	// (newModelQuery, no SoftDeletes scope).
	setMediaStatusSQL = `UPDATE media SET processing_status = ?1, updated_at = ?2
WHERE id = ?3 AND processing_status IS NOT ?1`
	// OptimizeMedia::failed updates what Media::find returns: a live row.
	setLiveMediaStatusSQL = `UPDATE media SET processing_status = ?1, updated_at = ?2
WHERE id = ?3 AND deleted_at IS NULL AND processing_status IS NOT ?1`
	// convertImage's and optimizeVideo's update, by id only: a row trashed
	// during the conversion is updated too, as PHP's save() does.
	finishImageConversionSQL = `UPDATE media SET path = ?1, mime_type = 'image/jpeg', size = ?2,
processing_status = 'complete', updated_at = ?3 WHERE id = ?4`
	finishVideoConversionSQL = `UPDATE media SET path = ?1, mime_type = 'video/mp4', size = ?2,
processing_status = 'complete', metadata = ?3, updated_at = ?4 WHERE id = ?5`
	// Media::withTrashed()->where('path', $path)->exists() (D9, Q5).
	mediaPathInUseWithTrashedSQL = `SELECT EXISTS (SELECT 1 FROM media WHERE path = ?)`
)

// MediaByID is Media::find: the live row with this id.
func MediaByID(ctx context.Context, q Querier, id int64) (Media, bool, error) {
	m, err := scanMedia(q.QueryRowContext(ctx, mediaByIDSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Media{}, false, nil
	}
	if err != nil {
		return Media{}, false, fmt.Errorf("store: media %d: %w", id, err)
	}
	return m, true, nil
}

// SetMediaStatus is $media->update(['processing_status' => ...]) on a row
// the caller read: it updates by id, trashed or not, and writes nothing
// when the status is already that one. It reports whether a row changed.
func SetMediaStatus(ctx context.Context, tx *Tx, id int64, status ProcessingStatus, now time.Time) (bool, error) {
	if _, err := ParseProcessingStatus(string(status)); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, setMediaStatusSQL, string(status), FormatTime(now), id)
	return affectedOne(fmt.Sprintf("media %d status", id), res, err)
}

// SetLiveMediaStatus is Media::find($id)?->update([...]): as SetMediaStatus,
// for a live row only (OptimizeMedia::failed).
func SetLiveMediaStatus(ctx context.Context, tx *Tx, id int64, status ProcessingStatus, now time.Time) (bool, error) {
	if _, err := ParseProcessingStatus(string(status)); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, setLiveMediaStatusSQL, string(status), FormatTime(now), id)
	return affectedOne(fmt.Sprintf("live media %d status", id), res, err)
}

// FinishImageConversion records a HEIC, HEIF or AVIF converted to JPEG: the
// new path (relative to data/media) and size, image/jpeg, complete. The
// metadata column is left as it was. It reports whether the row was still
// there (0 rows: force-deleted during the conversion).
func FinishImageConversion(ctx context.Context, tx *Tx, id int64, path string, size int64, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, finishImageConversionSQL, path, size, FormatTime(now), id)
	return affectedOne(fmt.Sprintf("finish image conversion of media %d", id), res, err)
}

// FinishVideoConversion records a MOV or WebM re-encoded to MP4: the new
// path and size, video/mp4, complete, and metadata, the JSON text Laravel's
// array cast writes for {width, height, duration} (the caller encodes it as
// PHP's json_encode does). It reports whether the row was still there.
func FinishVideoConversion(ctx context.Context, tx *Tx, id int64, path string, size int64, metadata string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, finishVideoConversionSQL, path, size, metadata, FormatTime(now), id)
	return affectedOne(fmt.Sprintf("finish video conversion of media %d", id), res, err)
}

// MediaPathInUse reports whether any media row, trashed included, stores
// its file at path (relative to data/media): such a file is never removed
// with an upload session (D9, Q5).
func MediaPathInUse(ctx context.Context, q Querier, path string) (bool, error) {
	var used bool
	if err := q.QueryRowContext(ctx, mediaPathInUseWithTrashedSQL, path).Scan(&used); err != nil {
		return false, fmt.Errorf("store: media using %q: %w", path, err)
	}
	return used, nil
}
