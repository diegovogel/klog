// Package sqlite is the only code that knows which SQLite driver the app
// uses: how a data source name is written, FTS5 registration on every
// connection, and how a unique-constraint or busy error is recognised
// (architecture 4.1). Everything else talks database/sql through a Driver,
// so storetest can run the same conformance suite against the fallback
// driver (go/tools/moderncdb, from phase 11) without the app importing it.
package sqlite

import (
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// Mode is what a connection is for.
type Mode int

const (
	// Write is the one write connection: WAL, foreign keys, BEGIN IMMEDIATE.
	Write Mode = iota
	// Read is a pooled reader that refuses writes (query_only).
	Read
	// Snapshot is the backup's own connection: mode=ro without query_only,
	// because query_only refuses the writes VACUUM INTO makes to its output
	// (architecture 4.6).
	Snapshot
	// Immutable reads a file that nothing else may be writing (the importer's
	// Laravel source): mode=ro&immutable=1, so no lock or journal file
	// appears beside it (architecture 14, step 3).
	Immutable
)

// Driver is one SQLite driver. Default is the app's; storetest takes any.
type Driver struct {
	Name     string
	DSN      func(path string, mode Mode) (string, error)
	Open     func(dsn string) (*sql.DB, error)
	IsUnique func(error) bool
	IsBusy   func(error) bool
	// IsInterrupt reports a statement that stopped because its context
	// ended.
	IsInterrupt func(error) bool
}

// Default is github.com/ncruces/go-sqlite3 (v0.39.0, SQLite 3.55.0).
var Default = Driver{
	Name:        "ncruces",
	DSN:         dsn,
	Open:        open,
	IsUnique:    isUnique,
	IsBusy:      isBusy,
	IsInterrupt: isInterrupt,
}

// Pragmas shared by every mode. busy_timeout comes first, as the driver
// documents; trusted_schema=OFF keeps SQL functions with side effects out of
// views and triggers a file might carry.
const basePragmas = "_pragma=busy_timeout(5000)&_pragma=trusted_schema(0)"

func dsn(path string, mode Mode) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	// EscapedPath percent-encodes ?, # and %, which SQLite's URI parser
	// would otherwise read as the query, fragment or an escape.
	uri := "file:" + (&url.URL{Path: filepath.ToSlash(abs)}).EscapedPath() + "?"
	// modeof gives the -wal file the database file's mode and owner when the
	// driver creates it (it would otherwise be 0666 less the umask, readable
	// by others in a 0755 folder). The database names itself, so a file this
	// connection creates keeps the mode it was created with.
	modeof := "modeof=" + escapeQueryValue(abs) + "&"
	switch mode {
	case Write:
		// _txlock is explicit: the driver's default changed once already
		// (plan, "Spike results").
		return uri + modeof + basePragmas + "&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_txlock=immediate", nil
	case Read:
		return uri + modeof + basePragmas + "&_pragma=foreign_keys(1)&_pragma=query_only(1)&_txlock=deferred", nil
	case Snapshot:
		return uri + "mode=ro&" + modeof + basePragmas + "&_txlock=deferred", nil
	case Immutable:
		return uri + "mode=ro&immutable=1&" + basePragmas + "&_txlock=deferred", nil
	}
	return "", errors.New("sqlite: unknown mode")
}

// escapeQueryValue percent-encodes every byte but unreserved ones, which
// SQLite's URI parser decodes back in a parameter value ('+' would stay a
// '+', so url.QueryEscape does not fit).
func escapeQueryValue(v string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-._~/", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// open registers FTS5 on every new connection: in this driver it is an
// extension, not compiled in.
func open(dsn string) (*sql.DB, error) {
	return driver.Open(dsn, fts5.Register)
}

func isUnique(err error) bool {
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT_PRIMARYKEY)
}

func isInterrupt(err error) bool { return errors.Is(err, sqlite3.INTERRUPT) }

func isBusy(err error) bool {
	return errors.Is(err, sqlite3.BUSY) || errors.Is(err, sqlite3.LOCKED)
}
