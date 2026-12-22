// Package store holds the schema, its migrations and every SQL statement of
// the app (architecture section 4). Reads take a Querier; every function
// that writes takes a *Tx, and only DB.Write makes one, so a write outside a
// transaction does not compile.
package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
)

// Querier is what reads run on: the read pool or a write transaction.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Tx is a write transaction on the one write connection.
type Tx struct {
	tx   *sql.Tx
	ctx  context.Context
	undo []func()
}

// OnRollback runs fn if the transaction does not commit: what a callback
// changed outside the database goes back with it.
func (t *Tx) OnRollback(fn func()) { t.undo = append(t.undo, fn) }

// Context is the transaction's context: the caller's, with its deadline and
// the in-Write marker (InWrite).
func (t *Tx) Context() context.Context { return t.ctx }

func (t *Tx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	observe(ctx, query)
	return t.tx.ExecContext(ctx, query, args...)
}

func (t *Tx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	observe(ctx, query)
	return t.tx.QueryContext(ctx, query, args...)
}

func (t *Tx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	observe(ctx, query)
	return t.tx.QueryRowContext(ctx, query, args...)
}

// readPool is the Querier DB.Read returns: the read pool, with each
// statement reported to the context's observer (ObserveStatements).
type readPool struct{ db *sql.DB }

func (r readPool) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	observe(ctx, query)
	return r.db.ExecContext(ctx, query, args...)
}

func (r readPool) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	observe(ctx, query)
	return r.db.QueryContext(ctx, query, args...)
}

func (r readPool) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	observe(ctx, query)
	return r.db.QueryRowContext(ctx, query, args...)
}

// DB is the app database: one write connection and a pool of readers.
type DB struct {
	w, r *sql.DB
	drv  sqlite.Driver
	path string
	// writer is the goroutine inside a Write callback, 0 when none: a Write
	// from that same goroutine is nested, whatever context it was given.
	writer atomic.Uint64
}

// ReadPoolSize is the number of reader connections (architecture 4.1).
const ReadPoolSize = 4

// WriteTimeout bounds a Write: a stuck writer fails the request instead of
// hanging it (requests have no deadline of their own).
const WriteTimeout = 15 * time.Second

// ErrNestedWrite is a Write called inside another Write's callback. On the
// one-connection pool the inner BeginTx would wait for its own caller.
var ErrNestedWrite = errors.New("store: Write called inside a Write callback")

type writeMarker struct{}

// Path is the database file.
func (db *DB) Path() string { return db.path }

// Driver is the driver the database was opened with.
func (db *DB) Driver() sqlite.Driver { return db.drv }

// Read is the read pool. Its connections refuse writes.
func (db *DB) Read() Querier { return readPool{db.r} }

// Write runs fn in one BEGIN IMMEDIATE transaction on the write connection,
// committing when fn returns nil. Callbacks must be short: no bcrypt, SMTP,
// child process, outbound HTTP, client-sized file copy, response writing,
// error-level log or nested Write (architecture 4.1).
func (db *DB) Write(ctx context.Context, fn func(tx *Tx) error) error {
	return db.WriteFor(ctx, WriteTimeout, fn)
}

// WriteFor is Write with a longer deadline, for migrations, the importer and
// the demo wipe.
func (db *DB) WriteFor(ctx context.Context, d time.Duration, fn func(tx *Tx) error) error {
	gid := goroutineID()
	// The goroutine check catches the usual mistake, an inner Write given
	// the outer ctx; the marker catches one given tx.Context() on another
	// goroutine.
	if InWrite(ctx) || db.writer.Load() == gid {
		if testing.Testing() {
			panic(ErrNestedWrite)
		}
		return ErrNestedWrite
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	ctx = context.WithValue(ctx, writeMarker{}, true)
	sqlTx, err := db.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	db.writer.Store(gid)
	// Both run on a panic in fn too, so the one write connection never stays
	// inside a transaction. Commit and Rollback free the connection before
	// this runs, so another goroutine's Write may already have stored its
	// own id: clear only ours.
	defer db.writer.CompareAndSwap(gid, 0)
	defer sqlTx.Rollback()
	t := &Tx{tx: sqlTx, ctx: ctx}
	committed := false
	defer func() {
		if !committed {
			for i := len(t.undo) - 1; i >= 0; i-- {
				t.undo[i]()
			}
		}
	}()
	if err := fn(t); err != nil {
		return ended(ctx, err)
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", ended(ctx, err))
	}
	committed = true
	return nil
}

// ended adds why ctx ended to database/sql's refusal of a transaction it has
// already rolled back for that, so a caller can tell a client that left from
// a failure.
func ended(ctx context.Context, err error) error {
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
		return fmt.Errorf("%w: %w", ctx.Err(), err)
	}
	return err
}

// goroutineID reads the current goroutine's id from its stack header
// ("goroutine 18 [running]:"). It only tells nested Writes apart from
// concurrent ones; nothing else depends on it.
func goroutineID() uint64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = bytes.TrimPrefix(b, []byte("goroutine "))
	if i := bytes.IndexByte(b, ' '); i > 0 {
		b = b[:i]
	}
	id, err := strconv.ParseUint(string(b), 10, 64)
	if err != nil {
		panic("store: cannot read the goroutine id from " + strconv.Quote(string(buf[:])))
	}
	return id
}

// InWrite reports whether ctx is inside a Write callback.
func InWrite(ctx context.Context) bool { return ctx.Value(writeMarker{}) != nil }

// Checkpoint folds the WAL into the database file and truncates it, so a
// stopped data folder is one file (architecture 8.3, step 5).
//
// A reader that holds the WAL past the busy timeout (a backup, a sqlite3
// shell) does not make the pragma fail: it answers a row whose first
// column is 1, and the WAL stays. That row is read, so the caller learns
// the folder is not one file yet.
func (db *DB) Checkpoint(ctx context.Context) error {
	var busy, logFrames, done int
	if err := db.w.QueryRowContext(ctx, checkpointSQL).Scan(&busy, &logFrames, &done); err != nil {
		return fmt.Errorf("store: checkpoint: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("store: checkpoint: another connection is reading the database, so the WAL was not truncated (%d of %d frames copied)", done, logFrames)
	}
	return nil
}

const checkpointSQL = `PRAGMA wal_checkpoint(TRUNCATE)`

// Close closes both pools; queries already running finish first.
func (db *DB) Close() error {
	return errors.Join(db.r.Close(), db.w.Close())
}

// IsUnique reports a unique or primary key violation.
func (db *DB) IsUnique(err error) bool { return db.drv.IsUnique(err) }

// IsInterrupted reports a statement stopped because its context ended.
func (db *DB) IsInterrupted(err error) bool {
	return db.drv.IsInterrupt != nil && db.drv.IsInterrupt(err)
}

// IsBusy reports a busy or locked database.
func (db *DB) IsBusy(err error) bool { return db.drv.IsBusy(err) }

func openPool(drv sqlite.Driver, path string, mode sqlite.Mode, size int) (*sql.DB, error) {
	dsn, err := drv.DSN(path, mode)
	if err != nil {
		return nil, err
	}
	pool, err := drv.Open(dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(size)
	pool.SetMaxIdleConns(size)
	pool.SetConnMaxLifetime(0)
	pool.SetConnMaxIdleTime(0)
	return pool, nil
}
