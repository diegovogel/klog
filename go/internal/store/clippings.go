package store

import (
	"context"
	"time"
)

// The content fetch's queries on web_clippings (FetchClippingContent.php).
// A clipping's title and content are not searched, so nothing here reindexes.

// maxFetchAttempts is FetchClippingContent::MAX_ATTEMPTS.
const maxFetchAttempts = 14

const (
	// PHP has no ORDER BY; SQLite scans the table, which is id order.
	clippingsNeedingContentSQL = `SELECT id, url FROM web_clippings
WHERE content IS NULL AND fetch_attempts < ?1 AND deleted_at IS NULL ORDER BY id LIMIT ?2`
	countClippingsNeedingContentSQL = `SELECT count(*) FROM web_clippings
WHERE content IS NULL AND fetch_attempts < ?1 AND deleted_at IS NULL`
	// Eloquent saves by key, so a clipping trashed meanwhile is updated too.
	incrementFetchAttemptsSQL = `UPDATE web_clippings SET fetch_attempts = fetch_attempts + 1, updated_at = ?1 WHERE id = ?2`
	setFetchedContentSQL      = `UPDATE web_clippings SET title = ?1, content = ?2, updated_at = ?3 WHERE id = ?4`
	// WebClipping::all(), for the developer's seed.
	liveClippingsSQL = `SELECT id FROM web_clippings WHERE deleted_at IS NULL ORDER BY id`
)

// PendingClipping is a clipping the content fetch or the screenshot run is to
// visit.
type PendingClipping struct {
	ID  int64
	URL string
}

// ClippingsNeedingContent is up to limit live clippings with no content and
// attempts left; all of them when limit is not above 0.
func ClippingsNeedingContent(ctx context.Context, q Querier, limit int64) ([]PendingClipping, error) {
	return pendingClippings(ctx, q, clippingsNeedingContentSQL, maxFetchAttempts, sqlLimit(limit))
}

func sqlLimit(n int64) int64 {
	if n <= 0 {
		return -1 // SQLite: no limit
	}
	return n
}

func pendingClippings(ctx context.Context, q Querier, query string, args ...any) ([]PendingClipping, error) {
	return queryRows(ctx, q, "pending web clippings", query, func(r rowScanner) (c PendingClipping, err error) {
		err = r.Scan(&c.ID, &c.URL)
		return c, err
	}, args...)
}

// CountClippingsNeedingContent counts what ClippingsNeedingContent would
// return with no limit.
func CountClippingsNeedingContent(ctx context.Context, q Querier) (n int, err error) {
	err = q.QueryRowContext(ctx, countClippingsNeedingContentSQL, maxFetchAttempts).Scan(&n)
	return n, err
}

// IncrementFetchAttempts counts one try at the clipping's content.
func IncrementFetchAttempts(ctx context.Context, tx *Tx, id int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, incrementFetchAttemptsSQL, FormatTime(now), id)
	return err
}

// SetClippingContent stores the text fetched for a clipping; content has
// been through sanitize.Extract.
func SetClippingContent(ctx context.Context, tx *Tx, id int64, title Text, content string, now time.Time) error {
	_, err := tx.ExecContext(ctx, setFetchedContentSQL, title, content, FormatTime(now), id)
	return err
}

// LiveClippingIDs are every clipping that is not trashed, by id.
func LiveClippingIDs(ctx context.Context, q Querier) ([]int64, error) {
	return queryIDs(ctx, q, "live clippings", liveClippingsSQL)
}
