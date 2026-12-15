package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// copyFiles is step 5: every file a row names goes from <from>'s private
// disk to <to>/media/ under the same relative path, and each incomplete
// upload session's chunk folder to <to>/chunks/<id>/. Each copy is read back
// and compared with the source by size and SHA-256. Folders are created
// 0700 and files 0600 (architecture 9.2); every written folder is fsynced.
func copyFiles(ctx context.Context, privateDir, to string, files []fileRef, chunkSessions []string, rep *Report) error {
	media, err := ensureRoot(filepath.Join(to, "media"))
	if err != nil {
		return err
	}
	defer media.Close()
	chunks, err := ensureRoot(filepath.Join(to, "chunks"))
	if err != nil {
		return err
	}
	defer chunks.Close()
	src, err := os.OpenRoot(privateDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && len(files) == 0 && len(chunkSessions) == 0 {
			return nil
		}
		return fmt.Errorf("the Laravel private disk: %w", err)
	}
	defer src.Close()

	named := map[string]bool{}
	dirs := map[string]bool{}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !filepath.IsLocal(f.path) || strings.Contains(f.path, `\`) {
			rep.Failures = append(rep.Failures, fmt.Sprintf("%s: path %q leaves the media folder", f.owner, f.path))
			continue
		}
		if named[f.path] {
			continue
		}
		named[f.path] = true
		switch err := copyVerified(src, f.path, media, f.path); {
		case errors.Is(err, fs.ErrNotExist):
			rep.MissingFiles = append(rep.MissingFiles, fmt.Sprintf("%s: %s", f.owner, f.path))
		case errors.Is(err, errMismatch):
			rep.MismatchedFiles = append(rep.MismatchedFiles, fmt.Sprintf("%s: %s", f.owner, f.path))
		case err != nil:
			return fmt.Errorf("%s: %w", f.owner, err)
		default:
			rep.CopiedFiles++
			dirs[filepath.Join(to, "media", filepath.Dir(f.path))] = true
		}
	}

	for _, id := range chunkSessions {
		if !filepath.IsLocal(id) || strings.ContainsAny(id, `/\`) {
			rep.Failures = append(rep.Failures, fmt.Sprintf("upload session %q: the id is not a folder name", id))
			continue
		}
		dir := path.Join("uploads", "chunks", id)
		entries, err := fs.ReadDir(src.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			rep.MissingChunks = append(rep.MissingChunks, id)
			continue
		}
		if err != nil {
			return fmt.Errorf("upload session %s chunks: %w", id, err)
		}
		for _, e := range entries {
			name := path.Join(dir, e.Name())
			named[name] = true
			if !e.Type().IsRegular() {
				continue
			}
			switch err := copyVerified(src, name, chunks, path.Join(id, e.Name())); {
			case errors.Is(err, errMismatch):
				rep.MismatchedFiles = append(rep.MismatchedFiles, "upload session "+id+": "+name)
			case err != nil:
				return fmt.Errorf("upload session %s: %w", id, err)
			default:
				rep.CopiedFiles++
			}
		}
		dirs[filepath.Join(to, "chunks", id)] = true
	}

	// Files no row names are listed, not copied.
	err = fs.WalkDir(src.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && !named[p] && path.Base(p) != ".gitignore" {
			rep.ExtraFiles = append(rep.ExtraFiles, p)
		}
		return nil
	})
	if err != nil {
		return err
	}

	sorted := make([]string, 0, len(dirs))
	for d := range dirs {
		sorted = append(sorted, d)
	}
	// Deepest first, so a folder is synced after the folders inside it.
	slices.SortFunc(sorted, func(a, b string) int {
		return strings.Count(b, string(filepath.Separator)) - strings.Count(a, string(filepath.Separator))
	})
	sorted = append(sorted, filepath.Join(to, "media"), filepath.Join(to, "chunks"), to)
	for _, d := range sorted {
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

var errMismatch = errors.New("importer: copy does not match its source")

func ensureRoot(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// copyVerified copies one file between roots, so neither path can leave its
// folder (a symlink in the source included), then reads the copy back.
func copyVerified(src *os.Root, srcName string, dst *os.Root, dstName string) error {
	in, err := src.Open(srcName)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", srcName)
	}
	if dir := path.Dir(dstName); dir != "." {
		if err := dst.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	out, err := dst.OpenFile(dstName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), in)
	if err == nil {
		err = out.Sync()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	want := h.Sum(nil)

	back, err := dst.Open(dstName)
	if err != nil {
		return err
	}
	defer back.Close()
	h.Reset()
	m, err := io.Copy(h, back)
	if err != nil {
		return err
	}
	if n != st.Size() || m != n || !bytes.Equal(h.Sum(nil), want) {
		return errMismatch
	}
	return nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("fsync %s: %w", dir, err)
	}
	return f.Close()
}
