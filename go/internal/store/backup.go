package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/diegovogel/klog/internal/sqlite"
)

// ErrBackupExists is a destination that already exists: a backup never
// replaces a file.
var ErrBackupExists = errors.New("store: backup destination already exists")

const vacuumIntoSQL = `VACUUM INTO ?`

// Backup writes a consistent snapshot of the database at path to dest
// (architecture 4.6). It runs beside a live server: its own read-only
// connection does not block the writer in WAL mode. The snapshot is made in
// a 0700 folder created beside dest, set to 0600, fsynced, then hard-linked
// to dest, which fails rather than replace an existing file; only after the
// temporary folder is gone and dest's folder is fsynced does it return nil.
func Backup(ctx context.Context, drv sqlite.Driver, path, dest string) (err error) {
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("%w: %s", ErrBackupExists, dest)
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("store: backup source: %w", err)
	}
	dir := filepath.Dir(dest)
	tmpDir, err := os.MkdirTemp(dir, ".klog-backup-")
	if err != nil {
		return fmt.Errorf("store: backup: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(tmpDir); rmErr != nil && err == nil {
			err = fmt.Errorf("store: backup: removing %s: %w", tmpDir, rmErr)
		}
	}()
	snapshot := filepath.Join(tmpDir, "klog.sqlite")

	err = withSnapshot(ctx, drv, path, func(db *sql.DB) error {
		// Any schema version is copied as it is (architecture 4.3), but only
		// a Klog database.
		if _, err := schemaVersion(ctx, db); err != nil {
			return err
		}
		_, err := db.ExecContext(ctx, vacuumIntoSQL, snapshot)
		return err
	})
	if err != nil {
		return fmt.Errorf("store: VACUUM INTO: %w", err)
	}

	if err := os.Chmod(snapshot, 0o600); err != nil {
		return err
	}
	if err := SyncPath(snapshot); err != nil {
		return err
	}
	if err := os.Link(snapshot, dest); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s", ErrBackupExists, dest)
		}
		return fmt.Errorf("store: backup: %w", err)
	}
	if err := os.RemoveAll(tmpDir); err != nil {
		return err
	}
	return SyncPath(dir)
}

// SyncPath fsyncs a file or folder.
func SyncPath(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("store: fsync %s: %w", p, err)
	}
	return f.Close()
}
