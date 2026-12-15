package store

import (
	"context"
	"fmt"
	"time"
)

// The jobs table (architecture 8.1): one row per queued job, claimed by the
// one worker.

const insertJobSQL = `INSERT INTO jobs (kind, payload, state, attempts, max_attempts, run_after, created_at)
VALUES (?, ?, 'queued', 0, ?, ?, ?)`

// EnqueueJob queues a job in the caller's transaction, so the row it is
// about and its job commit together (architecture 8.1).
func EnqueueJob(ctx context.Context, tx *Tx, kind, payload string, maxAttempts int, now time.Time) error {
	if _, err := tx.ExecContext(ctx, insertJobSQL, kind, payload, maxAttempts, now.Unix(), now.Unix()); err != nil {
		return fmt.Errorf("store: enqueue %s: %w", kind, err)
	}
	return nil
}
