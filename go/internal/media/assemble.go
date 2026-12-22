package media

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// sizeMismatchError is assembly's RuntimeException: its text is PHP's
// message, which the error log shows.
type sizeMismatchError struct{ expected, got int64 }

func (e *sizeMismatchError) Error() string {
	return fmt.Sprintf("Assembled file size mismatch: expected %d, got %d", e.expected, e.got)
}

func (e *sizeMismatchError) Unwrap() error { return ErrSizeMismatch }

// assemble is UploadController::assembleFile for a session whose chunks
// are all recorded, run by the request that took the session's assembling
// marker. The parts are joined into media/uploads/YYYY/MM/<uuid>.part (a
// fresh UUID, the month of now in UTC). A size other than the declared one
// removes it and is ErrSizeMismatch, keeping the chunks (and the marker, so
// a retry gets the 409 PHP gives). Otherwise the file takes the type its
// contents show (Resolve, never the client's claim alone): none deletes the
// file and the row (ErrUnsupportedUpload); otherwise the file gets that
// type's extension and the row its type, path and completed_at in one Write,
// which also drops the marker. A row a cancel deleted meanwhile removes the
// file and is ErrUploadGone, where PHP leaves the file with no row naming
// it. ctx never ends (StoreChunk ignores the request's end), so assembly
// finishes once begun.
//
// The chunk folder goes only after the Write that completes or deletes the
// row (PHP removes it before the sniff): until then the row records every
// index, and `klog backup --media` may take its snapshot, which must find
// the parts it names.
func (u *Uploads) assemble(ctx context.Context, s store.UploadSession) (store.UploadSession, error) {
	uuid, err := secret.UUID4(u.Rand)
	if err != nil {
		return s, fmt.Errorf("media: assembled file name: %w", err)
	}
	now := u.Now()
	dir := "uploads/" + now.UTC().Format("2006/01")
	if err := u.Data.MkdirAll("media/"+dir, 0o700); err != nil {
		return s, fmt.Errorf("media: upload folder: %w", err)
	}
	part := "media/" + dir + "/" + uuid + ".part"
	size, err := u.join(s, part)
	if err != nil {
		return s, err
	}
	if size != s.TotalSize {
		u.remove(part)
		return s, &sizeMismatchError{expected: s.TotalSize, got: size}
	}

	detected, err := u.sniffFile(part, size)
	if err != nil {
		u.remove(part)
		return s, err
	}
	t, ok := Resolve(detected, s.MimeType)
	if !ok {
		u.remove(part)
		err := u.DB.Write(ctx, func(tx *store.Tx) error {
			if _, err := store.DeleteUploadSession(tx.Context(), tx, s.ID); err != nil {
				return err
			}
			return store.DeleteKV(tx.Context(), tx, store.UploadAssemblingKey(s.ID))
		})
		if err != nil {
			return s, err
		}
		u.remove(chunkFolder(s.ID))
		return s, ErrUnsupportedUpload
	}

	final := dir + "/" + uuid + "." + t.Extension()
	if err := u.Data.Rename(part, "media/"+final); err != nil {
		u.remove(part)
		return s, sessionError("naming the assembled upload", err, s.ID)
	}
	// A row never names a file whose name is not on disk yet.
	if err := SyncFolders(u.Data, []string{final}); err != nil {
		u.remove("media/" + final)
		return s, err
	}
	var completed bool
	err = u.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		if completed, err = store.CompleteUploadSession(tx.Context(), tx, s.ID, t.Value, final, now); err != nil {
			return err
		}
		return store.DeleteKV(tx.Context(), tx, store.UploadAssemblingKey(s.ID))
	})
	if err != nil {
		u.remove("media/" + final)
		return s, err
	}
	u.remove(chunkFolder(s.ID))
	if !completed {
		u.remove("media/" + final)
		return s, ErrUploadGone
	}
	stamp := store.NewText(store.FormatTime(now))
	s.MimeType, s.Path, s.CompletedAt, s.UpdatedAt = t.Value, store.NewText(final), stamp, stamp
	return s, nil
}

// join writes the session's parts 0 to total-1, in order, to name (a new
// 0600 file) and returns its size. A part that is missing or unreadable
// removes the partial file: PHP's fopen warning, a 500.
func (u *Uploads) join(s store.UploadSession, name string) (int64, error) {
	out, err := u.Data.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, sessionError("assembling an upload", err, s.ID)
	}
	size, part, err := u.appendParts(s, out)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		u.remove(name)
		return 0, sessionError("assembling an upload", err, s.ID, slog.Int64("chunk_index", part))
	}
	return size, nil
}

// appendParts writes the parts to out in order. part is the index it failed
// at, -1 without a failure.
func (u *Uploads) appendParts(s store.UploadSession, out io.Writer) (size, part int64, err error) {
	for i := int64(0); i < s.TotalChunks; i++ {
		n, err := u.appendPart(partName(s.ID, i), out)
		size += n
		if err != nil {
			return size, i, err
		}
	}
	return size, -1, nil
}

func (u *Uploads) appendPart(name string, out io.Writer) (int64, error) {
	in, err := u.Data.Open(name)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	return io.Copy(out, in)
}

// sniffFile is the type Sniff (or a test's sniff) detects in the file.
func (u *Uploads) sniffFile(name string, size int64) (string, error) {
	f, err := u.Data.Open(name)
	if err != nil {
		return "", &fileError{what: "reading the assembled upload", err: err}
	}
	defer f.Close()
	sniff := u.hooks.sniff
	if sniff == nil {
		sniff = Sniff
	}
	t, err := sniff(f, size)
	if err != nil {
		return "", &fileError{what: "sniffing the assembled upload", err: err}
	}
	return t, nil
}
