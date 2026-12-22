package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
)

//go:embed schema/*.sql
var schemaFiles embed.FS

// ApplicationID marks a Klog database ("KLOG"), so a foreign SQLite file is
// never mistaken for one (architecture 4.3).
const ApplicationID = 0x4B4C4F47

// MigrationTimeout bounds the transaction that applies one schema file.
const MigrationTimeout = 2 * time.Minute

var (
	// ErrNotKlog is a file whose application_id is not Klog's, or an
	// unmarked file that already holds tables.
	ErrNotKlog = errors.New("not a Klog database")
	// ErrTooNew is a database migrated by a newer binary.
	ErrTooNew = errors.New("the database was migrated by a newer klog; this binary cannot use it")
	// ErrNeedsMigration is an older schema opened by a command that does not
	// migrate (only `serve` and `import-laravel` do).
	ErrNeedsMigration = errors.New("the database schema is older than this binary; start `klog serve` once to migrate it")
	// ErrNoDatabase is a command that does not create the database, run
	// before the first `klog serve`.
	ErrNoDatabase = errors.New("there is no database yet; start `klog serve` once to create it")
)

// Migration is one numbered schema file.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

var migrationName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)

// Migrations lists the embedded schema files in order. Versions start at 1
// and have no gaps.
func Migrations() ([]Migration, error) {
	entries, err := fs.ReadDir(schemaFiles, "schema")
	if err != nil {
		return nil, err
	}
	var out []Migration
	for _, e := range entries {
		m := migrationName.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("store: schema file %s is not named NNNN_name.sql", e.Name())
		}
		v, _ := strconv.Atoi(m[1])
		if v != len(out)+1 {
			return nil, fmt.Errorf("store: schema file %s: want version %d", e.Name(), len(out)+1)
		}
		b, err := fs.ReadFile(schemaFiles, path.Join("schema", e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, Migration{Version: v, Name: e.Name(), SQL: string(b)})
	}
	return out, nil
}

// LatestVersion is the newest schema version this binary knows.
func LatestVersion() int {
	ms, err := Migrations()
	if err != nil {
		panic(err)
	}
	return len(ms)
}

// Options says how Open treats the schema.
type Options struct {
	// Migrate creates a new database or brings an older one up to date
	// (`serve`, `import-laravel`). Without it, Open refuses anything but the
	// current version.
	Migrate bool
	// Now stamps schema_versions.applied_at.
	Now func() time.Time
}

// Open opens the database at path, creating the file when Migrate is set.
//
// A file that exists is first checked over a read-only connection: one that
// is not Klog's, has a newer schema, or cannot be read is refused before the
// write connection could put it in WAL mode or leave -wal and -shm files
// beside it. A new file is created 0600,
// and the database, -wal and -shm files are set to 0600 once open
// (architecture 9.2), since the data folder may be readable by others.
func Open(ctx context.Context, path string, drv sqlite.Driver, o Options) (*DB, error) {
	switch _, err := os.Stat(path); {
	case err == nil:
		// Any probe failure stops here, not only ErrNotKlog: the writer's
		// connection would otherwise touch a file nobody has checked. A
		// schema newer than this binary (a rollback) is refused here too.
		v, err := SchemaVersion(ctx, path, drv)
		if err != nil {
			return nil, err
		}
		ms, err := Migrations()
		if err != nil {
			return nil, err
		}
		if v > len(ms) {
			return nil, fmt.Errorf("%w (schema version %d, this binary knows %d)", ErrTooNew, v, len(ms))
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("store: %w", err)
	case !o.Migrate:
		return nil, fmt.Errorf("%w (%s)", ErrNoDatabase, path)
	default:
		// SQLite treats an empty file as a new database.
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, fmt.Errorf("store: creating %s: %w", path, err)
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
	}
	w, err := openPool(drv, path, sqlite.Write, 1)
	if err != nil {
		return nil, err
	}
	// Connecting the writer first puts the file in WAL mode before any
	// reader opens it.
	if err := w.PingContext(ctx); err != nil {
		w.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	r, err := openPool(drv, path, sqlite.Read, ReadPoolSize)
	if err != nil {
		w.Close()
		return nil, err
	}
	db := &DB{w: w, r: r, drv: drv, path: path}
	if err := db.prepareSchema(ctx, o); err != nil {
		db.Close()
		return nil, err
	}
	if err := restrictFiles(path); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// FileMode is the mode of the database and its -wal and -shm files.
const FileMode = 0o600

// restrictFiles sets the database and its -wal and -shm files to FileMode.
// The driver creates -shm with 0666 less the umask, and a database made by
// an earlier binary may be wider.
func restrictFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, FileMode); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}

func (db *DB) prepareSchema(ctx context.Context, o Options) error {
	version, err := schemaVersion(ctx, db.w)
	if err != nil {
		return err
	}
	ms, err := Migrations()
	if err != nil {
		return err
	}
	switch {
	case version > len(ms):
		return fmt.Errorf("%w (schema version %d, this binary knows %d)", ErrTooNew, version, len(ms))
	case version == len(ms):
		return nil
	case !o.Migrate:
		return fmt.Errorf("%w (schema version %d, this binary knows %d)", ErrNeedsMigration, version, len(ms))
	}
	if o.Now == nil {
		return errors.New("store: Options.Now is required to migrate")
	}
	for _, m := range ms[version:] {
		err := db.WriteFor(ctx, MigrationTimeout, func(tx *Tx) error {
			if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
				return fmt.Errorf("store: applying %s: %w", m.Name, err)
			}
			if m.Version == 1 {
				if _, err := tx.ExecContext(ctx, setApplicationIDSQL); err != nil {
					return err
				}
			}
			_, err := tx.ExecContext(ctx, insertSchemaVersionSQL, m.Version, o.Now().Unix())
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

const (
	applicationIDSQL       = `PRAGMA application_id`
	setApplicationIDSQL    = `PRAGMA application_id = 1263292231`
	countSchemaObjectsSQL  = `SELECT count(*) FROM sqlite_master`
	hasSchemaVersionsSQL   = `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_versions'`
	maxSchemaVersionSQL    = `SELECT coalesce(max(version), 0) FROM schema_versions`
	insertSchemaVersionSQL = `INSERT INTO schema_versions (version, applied_at) VALUES (?, ?)`
)

// schemaVersion reads the version of an open database: 0 for an empty file
// (a new database), ErrNotKlog for anything else that is not marked as Klog.
func schemaVersion(ctx context.Context, q Querier) (int, error) {
	var appID int64
	if err := q.QueryRowContext(ctx, applicationIDSQL).Scan(&appID); err != nil {
		return 0, fmt.Errorf("store: reading application_id: %w", err)
	}
	if appID != ApplicationID {
		var objects int
		if err := q.QueryRowContext(ctx, countSchemaObjectsSQL).Scan(&objects); err != nil {
			return 0, fmt.Errorf("store: reading the schema: %w", err)
		}
		if appID == 0 && objects == 0 {
			return 0, nil
		}
		return 0, ErrNotKlog
	}
	var has int
	if err := q.QueryRowContext(ctx, hasSchemaVersionsSQL).Scan(&has); err != nil {
		return 0, err
	}
	if has == 0 {
		return 0, ErrNotKlog
	}
	var v int
	if err := q.QueryRowContext(ctx, maxSchemaVersionSQL).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: reading schema_versions: %w", err)
	}
	return v, nil
}

// SchemaVersion opens path read-only, without migrating or creating it,
// and returns its schema version (`klog version`, `klog backup`).
func SchemaVersion(ctx context.Context, path string, drv sqlite.Driver) (int, error) {
	var v int
	err := withSnapshot(ctx, drv, path, func(db *sql.DB) error {
		var err error
		v, err = schemaVersion(ctx, db)
		return err
	})
	return v, err
}

// withSnapshot runs fn on a fresh mode=ro connection to an existing file.
// A read-only connection creates -wal and -shm beside a WAL database but
// cannot remove them when it closes, so afterwards a Klog database gets a
// short query-only connection whose close, when no other connection is
// open, removes them: a stopped data folder stays one file (architecture
// 4.6, 8.3). Beside a running server that close removes nothing.
func withSnapshot(ctx context.Context, drv sqlite.Driver, path string, fn func(*sql.DB) error) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	db, err := openPool(drv, path, sqlite.Snapshot, 1)
	if err != nil {
		return err
	}
	err = fn(db)
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return tidy(ctx, drv, path)
}

func tidy(ctx context.Context, drv sqlite.Driver, path string) error {
	db, err := openPool(drv, path, sqlite.Read, 1)
	if err != nil {
		return err
	}
	// A read opens the WAL, so that the close checkpoints and removes it.
	_, err = schemaVersion(ctx, db)
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	return err
}

// IntegrityCheck runs PRAGMA integrity_check on a fresh connection: on a
// connection with stale FTS5 state it can report corruption that is not
// there (plan, "Spike results").
func IntegrityCheck(ctx context.Context, path string, drv sqlite.Driver) error {
	return withSnapshot(ctx, drv, path, func(db *sql.DB) error {
		if _, err := schemaVersion(ctx, db); err != nil {
			return err
		}
		rows, err := db.QueryContext(ctx, integrityCheckSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		var problems []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			if s != "ok" {
				problems = append(problems, s)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(problems) > 0 {
			return fmt.Errorf("store: integrity_check: %v", problems)
		}
		return nil
	})
}

const integrityCheckSQL = `PRAGMA integrity_check`
