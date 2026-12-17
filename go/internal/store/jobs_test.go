package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func enqueue(t *testing.T, a *testkit.App, kind string, runAfter time.Time) int64 {
	t.Helper()
	var id int64
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if err := store.EnqueueJob(ctx, tx, kind, `{"n":1}`, 2, runAfter); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT max(id) FROM jobs`).Scan(&id)
	})
	return id
}

func job(t *testing.T, a *testkit.App, id int64) store.Job {
	t.Helper()
	j, ok, err := store.JobByID(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("job %d: %v (found %v)", id, err, ok)
	}
	return j
}

func claim(t *testing.T, a *testkit.App, now time.Time) (store.Job, bool) {
	t.Helper()
	var j store.Job
	var ok bool
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		j, ok, err = store.ClaimJob(ctx, tx, now)
		return err
	})
	return j, ok
}

// TestClaimJob_OldestReady: the ready job with the earliest run_after, then
// the lowest id, becomes running with one more attempt; a job not yet
// ready, running, done or failed is never claimed.
func TestClaimJob_OldestReady(t *testing.T) {
	a := testkit.New(t)
	now := a.Clock().Now()
	later := enqueue(t, a, "k", now.Add(time.Minute))
	second := enqueue(t, a, "k", now.Add(-time.Second))
	first := enqueue(t, a, "k", now.Add(-time.Hour))
	tie := enqueue(t, a, "k", now.Add(-time.Second))

	got, ok := claim(t, a, now)
	want := job(t, a, first)
	if !ok || got != want || got.State != store.JobRunning || got.Attempts != 1 || got.StartedAt != (store.Int{V: now.Unix(), Valid: true}) ||
		got.Kind != "k" || got.Payload != `{"n":1}` || got.MaxAttempts != 2 || got.RunAfter != now.Add(-time.Hour).Unix() ||
		got.CreatedAt != now.Add(-time.Hour).Unix() || got.FinishedAt.Valid || got.LastError.Valid {
		t.Fatalf("claimed %+v (%v), stored %+v", got, ok, want)
	}
	if got, _ := claim(t, a, now); got.ID != second {
		t.Fatalf("second claim %d, want %d", got.ID, second)
	}
	if got, _ := claim(t, a, now); got.ID != tie {
		t.Fatalf("third claim %d, want %d", got.ID, tie)
	}
	if got, ok := claim(t, a, now); ok {
		t.Fatalf("claimed %+v before its run_after", got)
	}
	if got, ok := claim(t, a, now.Add(time.Minute)); !ok || got.ID != later {
		t.Fatalf("at run_after: %+v, %v", got, ok)
	}
	if got, ok := claim(t, a, now.Add(time.Hour)); ok {
		t.Fatalf("claimed a running job: %+v", got)
	}
}

func exec(t *testing.T, a *testkit.App, fn func(ctx context.Context, tx *store.Tx) (bool, error)) bool {
	t.Helper()
	var ok bool
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		ok, err = fn(ctx, tx)
		return err
	})
	return ok
}

// TestRequeueJob_RefundsAttempt: a shutdown's requeue takes the attempt
// back; a crash's (no refund) keeps it; run_after, last_error and
// started_at are left; only a running job is requeued.
func TestRequeueJob_RefundsAttempt(t *testing.T) {
	a := testkit.New(t)
	now := a.Clock().Now()
	id := enqueue(t, a, "k", now)
	claim(t, a, now)
	before := job(t, a, id)
	if !exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) { return store.RequeueJob(ctx, tx, id, true) }) {
		t.Fatal("requeue reported no row")
	}
	got := job(t, a, id)
	want := before
	want.State, want.Attempts = store.JobQueued, 0
	if got != want {
		t.Fatalf("refunded %+v, want %+v", got, want)
	}
	if exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) { return store.RequeueJob(ctx, tx, id, true) }) {
		t.Fatal("a queued job was requeued")
	}
	claim(t, a, now)
	claim(t, a, now)
	if !exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) { return store.RequeueJob(ctx, tx, id, false) }) {
		t.Fatal("requeue reported no row")
	}
	if got := job(t, a, id); got.State != store.JobQueued || got.Attempts != 1 {
		t.Fatalf("without refund %+v", got)
	}
	// A refund never goes below zero.
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'running', attempts = 0 WHERE id = ?`, id)
		return err
	})
	exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) { return store.RequeueJob(ctx, tx, id, true) })
	if got := job(t, a, id); got.Attempts != 0 {
		t.Fatalf("attempts %d", got.Attempts)
	}
}

// TestJobOutcomes_OnlyFromRunning: finish, retry and fail write their
// columns, and each touches only a running job.
func TestJobOutcomes_OnlyFromRunning(t *testing.T) {
	a := testkit.New(t)
	now := a.Clock().Now()
	done, retried, failed := enqueue(t, a, "k", now), enqueue(t, a, "k", now), enqueue(t, a, "k", now)
	for range 3 {
		claim(t, a, now)
	}
	at := now.Add(time.Minute)
	if !exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) { return store.FinishJob(ctx, tx, done, at) }) ||
		!exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) {
			return store.RetryJob(ctx, tx, retried, "boom", at)
		}) ||
		!exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) {
			return store.FailJob(ctx, tx, failed, "bang", at)
		}) {
		t.Fatal("an outcome reported no row")
	}
	atInt := store.Int{V: at.Unix(), Valid: true}
	if j := job(t, a, done); j.State != store.JobDone || j.FinishedAt != atInt || j.LastError.Valid {
		t.Errorf("done %+v", j)
	}
	if j := job(t, a, retried); j.State != store.JobQueued || j.RunAfter != at.Unix() || j.LastError != store.NewText("boom") ||
		j.Attempts != 1 || j.FinishedAt.Valid {
		t.Errorf("retried %+v", j)
	}
	if j := job(t, a, failed); j.State != store.JobFailed || j.FinishedAt != atInt || j.LastError != store.NewText("bang") {
		t.Errorf("failed %+v", j)
	}
	for _, id := range []int64{done, retried, failed, 9999} {
		for name, fn := range map[string]func(ctx context.Context, tx *store.Tx) (bool, error){
			"finish": func(ctx context.Context, tx *store.Tx) (bool, error) { return store.FinishJob(ctx, tx, id, at) },
			"retry":  func(ctx context.Context, tx *store.Tx) (bool, error) { return store.RetryJob(ctx, tx, id, "x", at) },
			"fail":   func(ctx context.Context, tx *store.Tx) (bool, error) { return store.FailJob(ctx, tx, id, "x", at) },
		} {
			if exec(t, a, fn) {
				t.Errorf("%s of job %d, not running, reported a row", name, id)
			}
		}
	}
}

// TestStaleRunningJobs_InIDOrder lists only running jobs.
func TestStaleRunningJobs_InIDOrder(t *testing.T) {
	a := testkit.New(t)
	now := a.Clock().Now()
	ids := []int64{enqueue(t, a, "k", now), enqueue(t, a, "k", now), enqueue(t, a, "k", now)}
	enqueue(t, a, "k", now)
	for range 3 {
		claim(t, a, now)
	}
	exec(t, a, func(ctx context.Context, tx *store.Tx) (bool, error) { return store.FinishJob(ctx, tx, ids[1], now) })
	got, err := store.StaleRunningJobs(context.Background(), a.Store.Read())
	if err != nil || len(got) != 2 || got[0].ID != ids[0] || got[1].ID != ids[2] {
		t.Fatalf("%+v, %v", got, err)
	}
	if _, ok, err := store.JobByID(context.Background(), a.Store.Read(), 9999); ok || err != nil {
		t.Fatalf("missing job: %v, %v", ok, err)
	}
}

// TestJobs_UnknownStateIsAnError: a stored state outside the four is an
// error, never a default. The CHECK constraint refuses one, so the test
// turns ignore_check_constraints on for its update.
func TestJobs_UnknownStateIsAnError(t *testing.T) {
	a := testkit.New(t)
	id := enqueue(t, a, "k", a.Clock().Now())
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET state = 'paused' WHERE id = ?`, id)
		if _, perr := tx.ExecContext(ctx, `PRAGMA ignore_check_constraints = OFF`); err == nil {
			err = perr
		}
		return err
	})
	if _, _, err := store.JobByID(context.Background(), a.Store.Read(), id); err == nil {
		t.Fatal("no error for an unknown state")
	}
}
