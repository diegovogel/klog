package storetest

// Faults makes any one database call fail, as a full disk or a failing one
// can at any statement: a test runs an operation once for every call it
// makes, failing that one, and checks that the failure is reported and
// leaves nothing half done. It wraps the default driver's connections, so it
// knows that driver.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"

	sqlite3driver "github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"

	"github.com/diegovogel/klog/internal/sqlite"
)

// ErrFault is the failed call's error.
var ErrFault = errors.New("storetest: the database call failed")

// Faults counts the calls its driver's connections make (preparing or
// running a statement, beginning and committing a transaction) and fails the
// one it was armed for. Unarmed, it is the default driver.
type Faults struct {
	mu          sync.Mutex
	calls, fail int // fail is the call to fail, counted from 1; 0 is none
	failed      bool
}

// FailCall arms f: the nth call from now fails.
func (f *Faults) FailCall(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.fail, f.failed = 0, n, false
}

// Disarm ends it and reports whether that call was reached: false means the
// operation makes fewer calls.
func (f *Faults) Disarm() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = 0
	return f.failed
}

func (f *Faults) call() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls != f.fail {
		return nil
	}
	f.failed = true
	return ErrFault
}

// Driver is the default driver with f in front of its connections.
func (f *Faults) Driver() sqlite.Driver {
	d := sqlite.Default
	d.Name = "faults"
	d.Open = func(dsn string) (*sql.DB, error) {
		c, err := (&sqlite3driver.SQLite{}).OpenConnector(dsn)
		if err != nil {
			return nil, err
		}
		return sql.OpenDB(faultConnector{c, f}), nil
	}
	return d
}

type faultConnector struct {
	driver.Connector
	f *Faults
}

func (c faultConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	inner := conn.(sqlite3driver.Conn)
	// As sqlite.Default does on every connection.
	if err := fts5.Register(inner.Raw()); err != nil {
		inner.Close()
		return nil, err
	}
	return &faultConn{Conn: inner, f: c.f}, nil
}

type faultConn struct {
	sqlite3driver.Conn
	f *Faults
}

func (c *faultConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := c.f.call(); err != nil {
		return nil, err
	}
	tx, err := c.Conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return faultTx{tx, c.f}, nil
}

func (c *faultConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := c.f.call(); err != nil {
		return nil, err
	}
	return c.Conn.PrepareContext(ctx, query)
}

// ExecContext runs statements without arguments; with them the driver asks
// for PrepareContext, counted there.
func (c *faultConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if len(args) > 0 {
		return nil, driver.ErrSkip
	}
	if err := c.f.call(); err != nil {
		return nil, err
	}
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

type faultTx struct {
	driver.Tx
	f *Faults
}

// Commit that fails leaves the transaction rolled back, as SQLite's does.
func (t faultTx) Commit() error {
	if err := t.f.call(); err != nil {
		return errors.Join(err, t.Tx.Rollback())
	}
	return t.Tx.Commit()
}
