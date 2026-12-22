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
)

// PendingClipping is a clipping with no content yet.
type PendingClipping struct {
	ID  int64
	URL string
}

// ClippingsNeedingContent is up to limit live clippings with no content and
// attempts left; all of them when limit is not above 0.
func ClippingsNeedingContent(ctx context.Context, q Querier, limit int64) ([]PendingClipping, error) {
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	rows, err := q.QueryContext(ctx, clippingsNeedingContentSQL, maxFetchAttempts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingClipping
	for rows.Next() {
		var c PendingClipping
		if err := rows.Scan(&c.ID, &c.URL); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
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
