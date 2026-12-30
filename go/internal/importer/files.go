package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// copyFiles is step 5: every file a row names goes from <from>'s private
// disk to <to>/media/ under the same relative path, and each incomplete
// upload session's chunk folder to <to>/chunks/<id>/. Each copy is read back
// and compared with the source by size and SHA-256. Folders are created
// 0700 and files 0600 (architecture 9.2); every written folder is fsynced.
func copyFiles(ctx context.Context, privateDir, to string, files []fileRef, chunkSessions []chunkSession, rep *Report) error {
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
		case errors.Is(err, errNoSource) && f.upload:
			rep.MissingUploads = append(rep.MissingUploads, fmt.Sprintf("%s: %s", f.owner, f.path))
			delete(named, f.path) // a media row that names it too must still fail
		case errors.Is(err, errNoSource):
			rep.MissingFiles = append(rep.MissingFiles, fmt.Sprintf("%s: %s", f.owner, f.path))
		case errors.Is(err, errMismatch):
			rep.MismatchedFiles = append(rep.MismatchedFiles, fmt.Sprintf("%s: %s", f.owner, f.path))
		case err != nil:
			return fmt.Errorf("%s: %w", f.owner, err)
		default:
			rep.CopiedFiles++
			addFolders(dirs, filepath.Join(to, "media"), f.path)
		}
	}

	for _, cs := range chunkSessions {
		id := cs.id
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
		copied := map[string]bool{}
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
				copied[e.Name()] = true
				dirs[filepath.Join(to, "chunks", id)] = true // made by the first copy
			}
		}
		if !hasEveryChunk(cs.indices, copied) {
			rep.MissingChunks = append(rep.MissingChunks, id)
		}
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

	// Deepest first, so a folder is synced after the folders inside it.
	sorted := slices.SortedFunc(maps.Keys(dirs), func(a, b string) int {
		return strings.Count(b, string(filepath.Separator)) - strings.Count(a, string(filepath.Separator))
	})
	sorted = append(sorted, filepath.Join(to, "media"), filepath.Join(to, "chunks"), to)
	for _, d := range sorted {
		if err := syncPath(d); err != nil {
			return err
		}
	}
	return nil
}

var (
	errMismatch = errors.New("importer: copy does not match its source")
	// errNoSource is a missing file on Laravel's side only: a copy that is gone
	// when it is read back was not verified.
	errNoSource = errors.New("importer: the source has no such file")
)

func ensureRoot(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// copyVerified copies one file between roots, so neither path can leave its
// folder (a symlink in the source included), keeps its modification time, then
// reads the copy back.
func copyVerified(src *os.Root, srcName string, dst *os.Root, dstName string) error {
	in, err := src.Open(srcName)
	if errors.Is(err, fs.ErrNotExist) {
		return errNoSource
	}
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
		// The file's date and its Last-Modified stay the source's. The zero
		// time leaves the access time alone.
		err = dst.Chtimes(dstName, time.Time{}, st.ModTime())
	}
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

	back, err := openCopy(dst, dstName)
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

// openCopy opens a written copy to read it back; a test damages it first.
var openCopy = (*os.Root).Open

// syncPath is store.SyncPath; a test records the folders it is given.
var syncPath = store.SyncPath

// addFolders records every folder between base and the file at rel, so each
// folder the copy may have created gets its entry synced, not only the
// deepest (uploads/2026/01/x.jpg creates uploads, uploads/2026 and
// uploads/2026/01).
func addFolders(dirs map[string]bool, base, rel string) {
	for d := filepath.Dir(rel); d != "." && d != string(filepath.Separator); d = filepath.Dir(d) {
		dirs[filepath.Join(base, d)] = true
	}
}

// hasEveryChunk reports whether a regular file <index>.part was copied for
// every index the row records. UploadController.php names the file after the
// validated chunk_index as the form sent it, so the list holds strings ("0")
// from real uploads, and numbers in rows written by hand or by tests. Indices
// that do not parse count as missing: the session cannot be checked, so it
// is listed like one with a missing part.
func hasEveryChunk(indices string, copied map[string]bool) bool {
	var idx []json.RawMessage
	if err := json.Unmarshal([]byte(indices), &idx); err != nil {
		return false
	}
	for _, raw := range idx {
		var name string
		if err := json.Unmarshal(raw, &name); err != nil {
			var n json.Number
			if err := json.Unmarshal(raw, &n); err != nil {
				return false
			}
			name = n.String()
		}
		if !copied[name+".part"] {
			return false
		}
	}
	return true
}
