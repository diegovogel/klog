package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The screenshot command's queries (ScreenshotClippings.php). Screenshots are
// media of a clipping, which is not searched, so nothing here reindexes.

// maxScreenshotAttempts is ScreenshotClippings::MAX_ATTEMPTS.
const maxScreenshotAttempts = 14

const (
	// PHP has no ORDER BY; SQLite scans the table, which is id order.
	clippingsNeedingScreenshotSQL = `SELECT id, url FROM web_clippings
WHERE web_clippings.deleted_at IS NULL AND screenshot_attempts < ?1 AND NOT EXISTS (SELECT 1 FROM media
WHERE mediable_type = ?2 AND mediable_id = web_clippings.id AND media.deleted_at IS NULL) ORDER BY id LIMIT ?3`
	countClippingsNeedingScreenshotSQL = `SELECT count(*) FROM web_clippings
WHERE web_clippings.deleted_at IS NULL AND screenshot_attempts < ?1 AND NOT EXISTS (SELECT 1 FROM media
WHERE mediable_type = ?2 AND mediable_id = web_clippings.id AND media.deleted_at IS NULL)`
	// --force takes every live clipping, whatever its attempts.
	clippingsToRecaptureSQL = `SELECT id, url FROM web_clippings WHERE deleted_at IS NULL ORDER BY id LIMIT ?`
	// Eloquent saves by key, so a clipping trashed meanwhile is updated too.
	incrementScreenshotAttemptsSQL = `UPDATE web_clippings SET screenshot_attempts = screenshot_attempts + 1, updated_at = ?1 WHERE id = ?2`
	// $clipping->screenshot is the first live media row (morphOne).
	liveScreenshotSQL = `SELECT id, path FROM media WHERE mediable_type = ?1 AND mediable_id = ?2 AND deleted_at IS NULL
ORDER BY id LIMIT 1`
	softDeleteScreenshotSQL = `UPDATE media SET deleted_at = ?1, updated_at = ?1 WHERE id = ?2 AND deleted_at IS NULL`
	anyLiveClippingSQL      = `SELECT EXISTS (SELECT 1 FROM web_clippings WHERE deleted_at IS NULL)`
)

// ScreenshotClipping is a clipping to capture.
type ScreenshotClipping struct {
	ID  int64
	URL string
}

// ClippingsNeedingScreenshot is up to limit live clippings with no live
// screenshot and attempts left; all of them when limit is not above 0.
func ClippingsNeedingScreenshot(ctx context.Context, q Querier, limit int64) ([]ScreenshotClipping, error) {
	return screenshotClippings(ctx, q, clippingsNeedingScreenshotSQL, maxScreenshotAttempts, string(MediableWebClipping), sqlLimit(limit))
}

// ClippingsToRecapture is up to limit live clippings, with a screenshot or
// not; all of them when limit is not above 0.
func ClippingsToRecapture(ctx context.Context, q Querier, limit int64) ([]ScreenshotClipping, error) {
	return screenshotClippings(ctx, q, clippingsToRecaptureSQL, sqlLimit(limit))
}

func sqlLimit(n int64) int64 {
	if n <= 0 {
		return -1 // SQLite: no limit
	}
	return n
}

func screenshotClippings(ctx context.Context, q Querier, query string, args ...any) ([]ScreenshotClipping, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: clippings to screenshot: %w", err)
	}
	defer rows.Close()
	var out []ScreenshotClipping
	for rows.Next() {
		var c ScreenshotClipping
		if err := rows.Scan(&c.ID, &c.URL); err != nil {
			return nil, fmt.Errorf("store: clippings to screenshot: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// CountClippingsNeedingScreenshot counts what ClippingsNeedingScreenshot
// would return with no limit.
func CountClippingsNeedingScreenshot(ctx context.Context, q Querier) (n int, err error) {
	err = q.QueryRowContext(ctx, countClippingsNeedingScreenshotSQL, maxScreenshotAttempts, string(MediableWebClipping)).Scan(&n)
	return n, err
}

// IncrementScreenshotAttempts counts one try at the clipping's screenshot.
func IncrementScreenshotAttempts(ctx context.Context, tx *Tx, id int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, incrementScreenshotAttemptsSQL, FormatTime(now), id)
	return err
}

// LiveScreenshot returns the media id and path of the clipping's screenshot.
func LiveScreenshot(ctx context.Context, q Querier, clippingID int64) (id int64, path string, ok bool, err error) {
	err = q.QueryRowContext(ctx, liveScreenshotSQL, string(MediableWebClipping), clippingID).Scan(&id, &path)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, fmt.Errorf("store: screenshot of web clipping %d: %w", clippingID, err)
	}
	return id, path, true, nil
}

// SoftDeleteScreenshot is $old->delete().
func SoftDeleteScreenshot(ctx context.Context, tx *Tx, mediaID int64, now time.Time) error {
	if _, err := tx.ExecContext(ctx, softDeleteScreenshotSQL, FormatTime(now), mediaID); err != nil {
		return fmt.Errorf("store: soft delete screenshot %d: %w", mediaID, err)
	}
	return nil
}

// AnyLiveClipping reports whether there is a clipping to screenshot at all.
func AnyLiveClipping(ctx context.Context, q Querier) (ok bool, err error) {
	err = q.QueryRowContext(ctx, anyLiveClippingSQL).Scan(&ok)
	return ok, err
}
