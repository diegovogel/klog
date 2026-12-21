package media

import (
	"io"
	"os"
)

// Test hooks for the external media_test package (uploads_test.go), whose
// tests build an app through testkit, which package media's own tests
// cannot import.

// SetAfterPartStored runs f after a chunk's part is renamed into place and
// before its index is recorded.
func (u *Uploads) SetAfterPartStored(f func(id string, index int64)) { u.hooks.afterPartStored = f }

// SetBeforeAssemble runs f after the completing chunk released the
// session's lock and before assembly starts.
func (u *Uploads) SetBeforeAssemble(f func(id string)) { u.hooks.beforeAssemble = f }

// SetSniff replaces Sniff for assembled files.
func (u *Uploads) SetSniff(f func(r io.ReaderAt, size int64) (string, error)) { u.hooks.sniff = f }

// size is the number of keys held or waited for.
func (k *keyedMutex) size() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.m)
}

// LockedKeys is the number of sessions whose lock is held or waited for.
func (u *Uploads) LockedKeys() int { return u.locks.size() }

// SetSyncFolder replaces the folder sync until the returned restore runs.
func SetSyncFolder(f func(root *os.Root, name string) error) (restore func()) {
	old := syncFolder
	syncFolder = f
	return func() { syncFolder = old }
}

// SetCleanupPage sets how many expired sessions Cleanup lists per query
// until the returned restore runs.
func SetCleanupPage(n int) (restore func()) {
	old := cleanupPage
	cleanupPage = n
	return func() { cleanupPage = old }
}

// Builders of ISOBMFF bytes from convert_internal_test.go, for the
// converter's external tests.
var (
	BoxBytes = boxBytes
	FullBox  = fullBox
	HEIFFile = heifFile
)

// SetSyncFile replaces the converted file's sync until the returned
// restore runs.
func SetSyncFile(f func(root *os.Root, name string) error) (restore func()) {
	old := syncFile
	syncFile = f
	return func() { syncFile = old }
}
