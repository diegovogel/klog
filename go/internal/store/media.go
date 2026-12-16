package store

import (
	"context"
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
}

// PHP inserts with the column's default status, complete, and then updates
// to pending in the same second when the file needs optimizing; the row it
// leaves is the one this writes at once. metadata and captured_at stay NULL.
const insertMediaSQL = `INSERT INTO media (mediable_type, mediable_id, filename, original_filename, mime_type, size, path,
type, metadata, "order", processing_status, created_at, updated_at)
VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, NULL, ?9, ?10, ?11, ?11)`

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
		m.MimeType, m.Size, m.Path, string(m.Type), m.Order, string(m.Status), FormatTime(now))
	if err != nil {
		return 0, fmt.Errorf("store: insert media of %s %d: %w", m.MediableType, m.MediableID, err)
	}
	return res.LastInsertId()
}
