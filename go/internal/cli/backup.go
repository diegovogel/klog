package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// runBackup is `klog backup [--media] DEST` (architecture 4.6). Without
// --media, DEST is the database snapshot file. With it, DEST is a new
// folder laid out as a data folder: klog.sqlite, media/ and chunks/, the
// files consistent with the snapshot.
func runBackup(ctx context.Context, env *environment, args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	withMedia := fs.Bool("media", false, "also copy data/media/ and data/chunks/, consistent with the snapshot")
	rest, err := parseFlags(fs, args, 1)
	if err != nil {
		return err
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	dest := rest[0]
	if !*withMedia {
		if err := store.Backup(ctx, sqlite.Default, cfg.DatabasePath(), dest); err != nil {
			return err
		}
		fmt.Fprintf(env.io.Out, "Backed up %s to %s\n", cfg.DatabasePath(), dest)
		return nil
	}
	rep, err := backupWithMedia(ctx, cfg.DataDir, cfg.DatabasePath(), dest)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.io.Out, "Backed up %s, %d media files and %d chunk files to %s\n",
		cfg.DatabasePath(), rep.media, rep.chunks, dest)
	return nil
}

// mediaBackup counts the files a media backup wrote.
type mediaBackup struct {
	media, chunks int
}

// afterBackupSnapshot runs while the backup holds the removals lock, after
// the database snapshot and before the files are copied. Tests use it to
// act during the backup.
var afterBackupSnapshot = func() {}

// linkFile is os.Link; tests replace it to take the copy path.
var linkFile = os.Link

// backupWithMedia writes DEST as a folder: the database snapshot and
// copies of data/media/ and data/chunks/. It holds data/locks/file-removals
// exclusively from before the snapshot until every file is in place, so no
// file a snapshot row names can be removed before it is copied (every
// removal under those folders holds the lock shared, and a request's
// removal is deferred, never waits: media.Removals). Files are hard links
// where DEST is on the data folder's file system, else copies made 0600 in
// 0700 folders. Files that appear meanwhile are extras no snapshot row
// names. Everything is built in a temporary folder beside DEST, fsynced
// (files, then each folder once its entries are final), and renamed to
// DEST last, so a DEST that exists is complete.
func backupWithMedia(ctx context.Context, dataDir, dbPath, dest string) (rep mediaBackup, err error) {
	target, err := resolveDest(dest)
	if err != nil {
		return rep, err
	}
	if _, err := os.Lstat(target); err == nil {
		return rep, fmt.Errorf("%w: %s", store.ErrBackupExists, dest)
	}
	parent := filepath.Dir(target)
	if err := outsideCopied(dataDir, parent); err != nil {
		return rep, err
	}
	data, err := os.OpenRoot(dataDir)
	if err != nil {
		return rep, fmt.Errorf("opening the data folder: %w", err)
	}
	defer data.Close()
	tmp, err := os.MkdirTemp(parent, ".klog-backup-")
	if err != nil {
		return rep, fmt.Errorf("backup: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()

	release, err := config.Flock(ctx, data, config.FileRemovalsLock, false, config.LockRetry)
	if err != nil {
		return rep, fmt.Errorf("backup: %w", err)
	}
	locked := true
	defer func() {
		if locked {
			release()
		}
	}()
	if err := store.Backup(ctx, sqlite.Default, dbPath, filepath.Join(tmp, "klog.sqlite")); err != nil {
		return rep, err
	}
	afterBackupSnapshot()
	c := &treeCopy{ctx: ctx, data: data, dataDir: dataDir, dest: tmp}
	if rep.media, err = c.copy("media"); err != nil {
		return rep, err
	}
	if rep.chunks, err = c.copy("chunks"); err != nil {
		return rep, err
	}
	// Every file is in place: a removal may run from here on, and the
	// fsyncs below do not need the lock.
	release()
	locked = false

	for _, f := range c.files {
		if err := store.SyncPath(f); err != nil {
			return rep, err
		}
	}
	// Deepest folders first, then the backup folder itself.
	for _, d := range slices.Backward(c.dirs) {
		if err := store.SyncPath(d); err != nil {
			return rep, err
		}
	}
	if err := store.SyncPath(tmp); err != nil {
		return rep, err
	}
	// rename(2) replaces only an empty folder; one made at DEST since the
	// check above is the only thing this can replace.
	if err := os.Rename(tmp, target); err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, syscall.ENOTEMPTY) {
			return rep, fmt.Errorf("%w: %s", store.ErrBackupExists, dest)
		}
		return rep, fmt.Errorf("backup: %w", err)
	}
	return rep, store.SyncPath(parent)
}

// resolveDest is dest as the kernel finds it: absolute, with no symlink,
// "." or ".." in the folders above its last name, and no trailing slash.
// filepath.Dir, Abs and Join rewrite a path as text, which takes "dir/" as
// its own parent and reads "link/.." as the folder holding link instead of
// the one above its target.
func resolveDest(dest string) (string, error) {
	if dest == "" {
		return "", errors.New("backup: DEST is empty")
	}
	trimmed := strings.TrimRight(dest, "/")
	if trimmed == "" {
		return "/", nil
	}
	dir, name := filepath.Split(trimmed)
	if !filepath.IsAbs(dir) {
		// Getwd may answer $PWD, symlinks and all: resolve it with the rest.
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("backup: %w", err)
		}
		dir = wd + "/" + dir
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("backup: %w", err)
	}
	return filepath.Join(dir, name), nil
}

// outsideCopied refuses a destination folder, resolved, inside data/media/
// or data/chunks/: the backup would copy itself into itself until the paths
// grew too long. Folders are compared as files, so another spelling of one
// is seen too.
func outsideCopied(dataDir, dir string) error {
	for _, name := range []string{"media", "chunks"} {
		copied, err := os.Stat(filepath.Join(dataDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("backup: %w", err)
		}
		for d := dir; ; d = filepath.Dir(d) {
			st, err := os.Stat(d)
			if err != nil {
				return fmt.Errorf("backup: %w", err)
			}
			if os.SameFile(st, copied) {
				return fmt.Errorf("backup: DEST is inside %s, which the backup copies", filepath.Join(dataDir, name))
			}
			if d == filepath.Dir(d) {
				break
			}
		}
	}
	return nil
}

// treeCopy copies folders of the data folder into the backup folder.
type treeCopy struct {
	ctx     context.Context
	data    *os.Root
	dataDir string
	dest    string
	files   []string // written, in order
	dirs    []string // created, parents before children
}

// copy copies the folder name of the data folder (a missing one gives an
// empty folder) and returns how many files it wrote. A file that vanished
// between the listing and its copy is skipped: removals cannot run while
// the backup holds the lock, so only a name a rename replaced (an
// assembly's .part) can vanish, and no snapshot row names one.
func (c *treeCopy) copy(name string) (int, error) {
	top := filepath.Join(c.dest, name)
	if err := c.mkdir(top); err != nil {
		return 0, err
	}
	src, err := c.data.OpenRoot(name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("backup: opening %s: %w", name, err)
	}
	defer src.Close()
	n := 0
	err = fs.WalkDir(src.FS(), ".", func(rel string, d fs.DirEntry, walkErr error) error {
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if rel != "." && errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("backup: reading %s: %w", path.Join(name, rel), walkErr)
		}
		if rel == "." {
			return nil
		}
		to := filepath.Join(top, filepath.FromSlash(rel))
		switch {
		case d.IsDir():
			return c.mkdir(to)
		case d.Type().IsRegular():
			copied, err := c.file(src, name, rel, to)
			if copied {
				n++
			}
			return err
		default:
			return fmt.Errorf("backup: %s is not a regular file or folder", path.Join(name, rel))
		}
	})
	return n, err
}

func (c *treeCopy) mkdir(p string) error {
	if err := os.Mkdir(p, 0o700); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	c.dirs = append(c.dirs, p)
	return nil
}

// file hard-links the file rel of the folder name into to, or copies it
// when the link cannot be made (another file system, or one without hard
// links). copied is false for a file that vanished.
func (c *treeCopy) file(src *os.Root, name, rel, to string) (copied bool, err error) {
	from := filepath.Join(c.dataDir, name, filepath.FromSlash(rel))
	err = linkFile(from, to)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case errors.Is(err, syscall.EXDEV), errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EMLINK),
		errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EOPNOTSUPP):
		ok, err := copyRegular(src, rel, to)
		if err != nil || !ok {
			return false, err
		}
	default:
		return false, fmt.Errorf("backup: %w", err)
	}
	c.files = append(c.files, to)
	return true, nil
}

// copyRegular copies the regular file rel of src to a new file to, made
// 0600. ok is false when rel vanished.
func copyRegular(src *os.Root, rel, to string) (ok bool, err error) {
	in, err := src.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("backup: %w", err)
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil {
		return false, fmt.Errorf("backup: %w", err)
	} else if !st.Mode().IsRegular() {
		return false, fmt.Errorf("backup: %s is not a regular file", rel)
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, fmt.Errorf("backup: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return false, fmt.Errorf("backup: copying %s: %w", rel, err)
	}
	if err := out.Close(); err != nil {
		return false, fmt.Errorf("backup: %w", err)
	}
	return true, nil
}
