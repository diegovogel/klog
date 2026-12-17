package media

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Place moves a spooled request file into media/uploads/YYYY/MM/<id>.<ext>
// of the data folder (YYYY/MM of now in UTC, as storeFile's now() under
// the app's UTC timezone) with one Rename on the data root, and returns the
// path relative to media/, the value of media.path. Folders it creates are
// 0700 and the file is 0600 (architecture 9.2).
//
// spooled is a path in the data folder's tmp/ ("tmp/" + the spool name)
// and must be a regular file, not a symlink; id must be a lowercase UUID and
// ext ASCII letters and digits, so the stored name never comes from the
// client. An existing file at the destination is an error, never
// overwritten. On any error no file is placed. Place does not sync the
// folder: the caller syncs the folders of everything it placed once, with
// SyncFolders, before it writes rows that point at them.
func Place(root *os.Root, spooled string, now time.Time, id, ext string) (string, error) {
	if !localPath(spooled) || !strings.HasPrefix(spooled, "tmp/") {
		return "", fmt.Errorf("media: spooled path %q is not inside the data folder's tmp/", spooled)
	}
	if !isUUID(id) {
		return "", fmt.Errorf("media: %q is not a lowercase UUID", id)
	}
	if !isExtension(ext) {
		return "", fmt.Errorf("media: extension %q is not ASCII letters and digits", ext)
	}
	fi, err := root.Lstat(spooled)
	if err != nil {
		return "", fmt.Errorf("media: spooled file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("media: spooled path %q is not a regular file", spooled)
	}
	if err := root.Chmod(spooled, 0o600); err != nil {
		return "", fmt.Errorf("media: spooled file: %w", err)
	}
	dir := "uploads/" + now.UTC().Format("2006/01")
	rel := dir + "/" + id + "." + ext
	if err := root.MkdirAll("media/"+dir, 0o700); err != nil {
		return "", fmt.Errorf("media: upload folder: %w", err)
	}
	if _, err := root.Lstat("media/" + rel); err == nil {
		return "", fmt.Errorf("media: %s already exists", rel)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("media: %s: %w", rel, err)
	}
	if err := root.Rename(spooled, "media/"+rel); err != nil {
		return "", fmt.Errorf("media: placing the upload: %w", err)
	}
	return rel, nil
}

// SyncFolders fsyncs the folder of each placed path (relative to media/)
// once, so the new names are on disk. A request's files all land in one
// month folder, so it syncs that folder once, not once per file.
func SyncFolders(root *os.Root, paths []string) error {
	var done []string
	for _, p := range paths {
		dir := "media/" + p[:strings.LastIndexByte(p, '/')+1]
		if slices.Contains(done, dir) {
			continue
		}
		done = append(done, dir)
		if err := syncFolder(root, strings.TrimSuffix(dir, "/")); err != nil {
			return err
		}
	}
	return nil
}

// Remove deletes media/<path> from the data folder (a placed file whose row
// was never written, or a deleted media row's file). A missing file is not
// an error.
func Remove(root *os.Root, path string) error {
	if !localPath(path) {
		return fmt.Errorf("media: path %q is not inside the media folder", path)
	}
	if err := root.Remove("media/" + path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("media: removing %s: %w", path, err)
	}
	return nil
}

// syncFolder is syncDir; a test replaces it to count or fail syncs.
var syncFolder = syncDir

// syncDir fsyncs a folder, so the new name in it is on disk. The file's
// bytes and the folders MkdirAll created are not synced (PHP's putFileAs
// syncs neither): after a crash the name can point at a file that lost its
// last writes.
func syncDir(root *os.Root, dir string) error {
	d, err := root.Open(dir)
	if err != nil {
		return fmt.Errorf("media: %s: %w", dir, err)
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("media: syncing %s: %w", dir, err)
	}
	return nil
}

// localPath is a relative, slash-separated path that stays inside its root
// lexically (os.Root also refuses symlinks that leave it).
func localPath(p string) bool {
	return p != "" && filepath.IsLocal(p) && !strings.ContainsAny(p, "\\\x00")
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range []byte(s) {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
				return false
			}
		}
	}
	return true
}

func isExtension(s string) bool {
	if s == "" || len(s) > 16 {
		return false
	}
	for _, c := range []byte(s) {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			return false
		}
	}
	return true
}
