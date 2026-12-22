package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// The jobs table (architecture 8.1): one row per queued job, claimed by the
// one worker. Its times are Unix seconds.

// JobState is jobs.state.
type JobState string

const (
	JobQueued  JobState = "queued"
	JobRunning JobState = "running"
	JobDone    JobState = "done"
	JobFailed  JobState = "failed"
)

// Job is a jobs row.
type Job struct {
	ID          int64
	Kind        string
	Payload     string
	State       JobState
	Attempts    int // including a running one
	MaxAttempts int
	RunAfter    int64
	StartedAt   Int
	FinishedAt  Int
	LastError   Text
	CreatedAt   int64
}

const (
	insertJobSQL = `INSERT INTO jobs (kind, payload, state, attempts, max_attempts, run_after, created_at)
VALUES (?, ?, 'queued', 0, ?, ?, ?)`
	// The oldest ready job, by run_after then id, becomes running with one
	// more attempt, in one statement.
	claimJobSQL = `UPDATE jobs SET state = 'running', attempts = attempts + 1, started_at = ?1
WHERE id = (SELECT id FROM jobs WHERE state = 'queued' AND run_after <= ?1 ORDER BY run_after, id LIMIT 1)
RETURNING id, kind, payload, state, attempts, max_attempts, run_after, started_at, finished_at, last_error, created_at`
	finishJobSQL = `UPDATE jobs SET state = 'done', finished_at = ?1 WHERE id = ?2 AND state = 'running'`
	// No backoff, as Laravel's database queue releases a failed job at once.
	retryJobSQL = `UPDATE jobs SET state = 'queued', run_after = ?1, last_error = ?2 WHERE id = ?3 AND state = 'running'`
	failJobSQL  = `UPDATE jobs SET state = 'failed', finished_at = ?1, last_error = ?2 WHERE id = ?3 AND state = 'running'`
	// A refund takes back the attempt the claim counted (a job stopped by a
	// shutdown, not by its own failure).
	requeueJobSQL       = `UPDATE jobs SET state = 'queued', attempts = max(attempts - ?1, 0) WHERE id = ?2 AND state = 'running'`
	staleRunningJobsSQL = `SELECT id, kind, payload, state, attempts, max_attempts, run_after, started_at, finished_at,
last_error, created_at FROM jobs WHERE state = 'running' ORDER BY id`
	jobOpenSQL            = `SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = ? AND state IN ('queued', 'running'))`
	deleteFinishedJobsSQL = `DELETE FROM jobs WHERE state IN ('done', 'failed') AND finished_at < ?`
	jobByIDSQL            = `SELECT id, kind, payload, state, attempts, max_attempts, run_after, started_at, finished_at,
last_error, created_at FROM jobs WHERE id = ?`
)

// EnqueueJob queues a job in the caller's transaction, so the row it is
// about and its job commit together (architecture 8.1).
func EnqueueJob(ctx context.Context, tx *Tx, kind, payload string, maxAttempts int, now time.Time) error {
	if _, err := tx.ExecContext(ctx, insertJobSQL, kind, payload, maxAttempts, now.Unix(), now.Unix()); err != nil {
		return fmt.Errorf("store: enqueue %s: %w", kind, err)
	}
	return nil
}

func scanJob(r rowScanner) (Job, error) {
	var j Job
	var state string
	if err := r.Scan(&j.ID, &j.Kind, &j.Payload, &state, &j.Attempts, &j.MaxAttempts, &j.RunAfter, &j.StartedAt,
		&j.FinishedAt, &j.LastError, &j.CreatedAt); err != nil {
		return Job{}, err
	}
	switch s := JobState(state); s {
	case JobQueued, JobRunning, JobDone, JobFailed:
		j.State = s
	default:
		return Job{}, fmt.Errorf("job %d: unknown state %q", j.ID, state)
	}
	return j, nil
}

// ClaimJob takes the oldest job ready at now (queued, run_after reached):
// it becomes running, started now, with its attempts counted up. ok is
// false when no job is ready.
func ClaimJob(ctx context.Context, tx *Tx, now time.Time) (Job, bool, error) {
	j, err := scanJob(tx.QueryRowContext(ctx, claimJobSQL, now.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, fmt.Errorf("store: claim job: %w", err)
	}
	return j, true, nil
}

// FinishJob marks a running job done. It reports whether the job was
// running.
func FinishJob(ctx context.Context, tx *Tx, id int64, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, finishJobSQL, now.Unix(), id)
	return affectedOne(fmt.Sprintf("finish job %d", id), res, err)
}

// RetryJob puts a running job that failed back in the queue, ready now,
// with the failure as last_error; its attempt stays counted. It reports
// whether the job was running.
func RetryJob(ctx context.Context, tx *Tx, id int64, lastError string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, retryJobSQL, now.Unix(), lastError, id)
	return affectedOne(fmt.Sprintf("retry job %d", id), res, err)
}

// FailJob marks a running job failed for good, with the failure as
// last_error. It reports whether the job was running.
func FailJob(ctx context.Context, tx *Tx, id int64, lastError string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, failJobSQL, now.Unix(), lastError, id)
	return affectedOne(fmt.Sprintf("fail job %d", id), res, err)
}

// RequeueJob puts a running job back in the queue as it was: run_after and
// last_error unchanged, and with refund its attempt taken back (a shutdown
// stopped it; architecture 8.3). Without refund the attempt stays counted
// (a crash left it running; jobs.Recover). It reports whether the job was
// running.
func RequeueJob(ctx context.Context, tx *Tx, id int64, refund bool) (bool, error) {
	n := 0
	if refund {
		n = 1
	}
	res, err := tx.ExecContext(ctx, requeueJobSQL, n, id)
	return affectedOne(fmt.Sprintf("requeue job %d", id), res, err)
}

// StaleRunningJobs lists the jobs left running, in id order: at start, no
// worker runs any, so a process that died left them (jobs.Recover).
func StaleRunningJobs(ctx context.Context, q Querier) ([]Job, error) {
	return queryRows(ctx, q, "running jobs", staleRunningJobsSQL, scanJob)
}

// JobOpen reports whether a job of the kind is queued or running.
func JobOpen(ctx context.Context, q Querier, kind string) (bool, error) {
	var open bool
	if err := q.QueryRowContext(ctx, jobOpenSQL, kind).Scan(&open); err != nil {
		return false, fmt.Errorf("store: open %s job: %w", kind, err)
	}
	return open, nil
}

// DeleteFinishedJobs removes the done and failed jobs that finished before
// `before`, in Unix seconds, and returns how many.
func DeleteFinishedJobs(ctx context.Context, tx *Tx, before int64) (int64, error) {
	res, err := tx.ExecContext(ctx, deleteFinishedJobsSQL, before)
	if err != nil {
		return 0, fmt.Errorf("store: delete finished jobs: %w", err)
	}
	return res.RowsAffected()
}

// JobByID reads a jobs row.
func JobByID(ctx context.Context, q Querier, id int64) (Job, bool, error) {
	j, err := scanJob(q.QueryRowContext(ctx, jobByIDSQL, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, fmt.Errorf("store: job %d: %w", id, err)
	}
	return j, true, nil
}
