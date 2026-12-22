package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
)

// Chunked uploads (UploadController, architecture 9.3). A session's chunk
// parts live in data/chunks/<id>/<index>.part; the assembled file goes to
// data/media/uploads/YYYY/MM/<uuid>.<ext>, the session's path relative to
// media/. Storing a chunk and cancelling run under the session's keyed
// mutex, where PHP takes the session's cache lock (D6, D37); assembly runs
// after it, outside any Write, in the one request whose chunk completed the
// set (the store.UploadAssemblingKey marker).

var (
	// ErrUploadComplete is the 409 of a chunk for a session whose chunks
	// are all recorded.
	ErrUploadComplete = errors.New("upload already complete")
	// ErrChunksExceedSize is the 422 of a chunk that would take the stored
	// parts past the session's declared size (D6).
	ErrChunksExceedSize = errors.New("chunks exceed declared size")
	// ErrUnsupportedUpload is the 422 of an assembled file whose contents
	// are no supported format; the session row is deleted with it.
	ErrUnsupportedUpload = errors.New("unsupported upload contents")
	// ErrSizeMismatch is the 500 of an assembled file whose size is not
	// the declared one; its chunks are kept.
	ErrSizeMismatch = errors.New("assembled size mismatch")
	// ErrUploadGone is a session row deleted while a chunk, an assembly or
	// a cancel waited for it (a cancel or an attach won): the 404 whose
	// message names no id.
	ErrUploadGone = errors.New("upload session gone")
)

// DefaultUploadLockWait is how long a chunk or a cancel waits for its
// session's lock before failing with a 500
// (UploadController::LOCK_WAIT_SECONDS).
const DefaultUploadLockWait = 10 * time.Second

// Uploads stores chunks, assembles them and cancels sessions. One value
// serves the whole process, since the keyed mutex is only shared through
// it.
type Uploads struct {
	DB       *store.DB
	Data     *os.Root // the data folder
	Now      func() time.Time
	Rand     io.Reader
	Logger   *slog.Logger
	Removals *Removals
	// LockWait replaces DefaultUploadLockWait when positive (tests).
	LockWait time.Duration

	locks keyedMutex
	hooks uploadHooks
}

// uploadHooks let tests act at the points where requests interleave. Nil
// hooks do nothing; sniff nil is Sniff.
type uploadHooks struct {
	afterPartStored func(id string, index int64) // a part was renamed into place, not yet recorded
	beforeAssemble  func(id string)              // the session's lock is released, assembly not started
	sniff           func(r io.ReaderAt, size int64) (string, error)
}

// InitInput is a validated uploads.init request.
type InitInput struct {
	UserID           int64
	OriginalFilename string
	MimeType         string
	TotalSize        int64
	TotalChunks      int64
}

// Init creates the session (UploadSession::create, with a time-ordered
// UUID as HasUuids makes) and its chunk folder, and returns its id.
func (u *Uploads) Init(ctx context.Context, in InitInput) (string, error) {
	now := u.Now()
	id, err := secret.UUID7(u.Rand, now)
	if err != nil {
		return "", fmt.Errorf("media: upload session id: %w", err)
	}
	err = u.DB.Write(ctx, func(tx *store.Tx) error {
		return store.CreateUploadSession(tx.Context(), tx, store.NewUploadSession{
			ID: id, UserID: in.UserID, OriginalFilename: in.OriginalFilename, MimeType: in.MimeType,
			TotalSize: in.TotalSize, TotalChunks: in.TotalChunks,
		}, now)
	})
	if err != nil {
		return "", err
	}
	// PHP's makeDirectory returns false on failure and init still answers
	// 201; the chunk route makes the folder again.
	if err := u.Data.MkdirAll(chunkFolder(id), 0o700); err != nil {
		u.logger().Warn("An upload's chunk folder could not be made", "name", chunkFolder(id), "error", err.Error())
	}
	return id, nil
}

// ChunkInput is a validated uploads.chunk request: the session the route
// bound (owned by the signed-in user), the chunk's index as an integer
// (D74), and the spooled part ("tmp/" + its spool name) and its size.
type ChunkInput struct {
	Session store.UploadSession
	Index   int64
	Spooled string
	Size    int64
}

// ChunkResult is the chunk's JSON answer.
type ChunkResult struct {
	Received, Total int64
	Complete        bool
	ID              string
}

// StoreChunk is UploadController::chunk after its validation. A session
// already complete is ErrUploadComplete. Under the session's lock the row is
// read again: gone is ErrUploadGone, complete (another request finished the
// set while this one waited) ErrUploadComplete. The stored parts other
// than this index plus this chunk must fit the declared size
// (ErrChunksExceedSize, D6). The part then replaces any earlier one of the
// same index and its index is recorded once (D37). The request whose index
// completed the set assembles the file after the lock is released. When
// that fails for any reason but the file's type, its index is taken back so
// that a retry assembles again (D146), unless the parts are short of the
// declared size or the contents make the type detector fail: the client chose
// those, so the set stays recorded.
//
// The request's end is ignored, as PHP-FPM finishes a request whose client
// left: the upload script aborts a chunk when a file is removed mid-upload
// (it sends the cancel only for a finished upload, so the session waits for
// the cleanup), and that must neither log an error nor leave a part stored
// but not recorded, or a file assembled with no row. The lock wait still
// ends after LockWait.
func (u *Uploads) StoreChunk(ctx context.Context, in ChunkInput) (ChunkResult, error) {
	ctx = context.WithoutCancel(ctx)
	s := in.Session
	if s.ReceivedChunks == s.TotalChunks {
		return ChunkResult{}, ErrUploadComplete
	}
	if !sessionID(s.ID) {
		return ChunkResult{}, fmt.Errorf("media: upload session id %q is not a UUID", s.ID)
	}
	// Clean too: filepath.IsLocal accepts "tmp/../media/x".
	if !underDir(in.Spooled, "tmp") {
		return ChunkResult{}, fmt.Errorf("media: spooled chunk %q is not inside the data folder's tmp/", in.Spooled)
	}
	unlock, err := u.Lock(ctx, s.ID)
	if err != nil {
		return ChunkResult{}, err
	}
	added, short, err := u.storeLocked(ctx, in)
	unlock()
	if err != nil {
		return ChunkResult{}, err
	}
	s = added.Session
	if added.Assemble {
		if h := u.hooks.beforeAssemble; h != nil {
			h(s.ID)
		}
		done, err := u.assemble(ctx, s)
		if err != nil {
			if !short && !errors.Is(err, ErrIndirectLimit) && !errors.Is(err, ErrUnsupportedUpload) && !errors.Is(err, ErrUploadGone) {
				u.reopen(ctx, s.ID, in.Index)
			}
			return ChunkResult{}, err
		}
		s = done
	}
	return ChunkResult{Received: s.ReceivedChunks, Total: s.TotalChunks, Complete: s.ReceivedChunks == s.TotalChunks, ID: s.ID}, nil
}

// storeLocked is the body of the chunk's lock. short says that the parts,
// this one included, come to less than the declared size.
func (u *Uploads) storeLocked(ctx context.Context, in ChunkInput) (added store.ChunkAdded, short bool, err error) {
	id := in.Session.ID
	s, ok, err := store.UploadSessionByRouteKey(ctx, u.DB.Read(), id)
	switch {
	case err != nil:
		return store.ChunkAdded{}, false, err
	case !ok:
		return store.ChunkAdded{}, false, ErrUploadGone
	case s.ReceivedChunks == s.TotalChunks:
		return store.ChunkAdded{}, false, ErrUploadComplete
	}
	stored, err := u.storedBytes(id, in.Index)
	if err != nil {
		return store.ChunkAdded{}, false, err
	}
	if stored+in.Size > s.TotalSize {
		return store.ChunkAdded{}, false, ErrChunksExceedSize
	}
	// putFileAs creates the folder, which an imported session may lack.
	dir := chunkFolder(id)
	if err := u.Data.MkdirAll(dir, 0o700); err != nil {
		return store.ChunkAdded{}, false, sessionError("an upload's chunk folder", err, id)
	}
	if err := u.Data.Rename(in.Spooled, partName(id, in.Index)); err != nil {
		return store.ChunkAdded{}, false, sessionError("storing an upload chunk", err, id)
	}
	if h := u.hooks.afterPartStored; h != nil {
		h(id, in.Index)
	}
	err = u.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		added, err = store.AddChunkIndex(tx.Context(), tx, id, in.Index, u.Now())
		return err
	})
	if errors.Is(err, store.ErrNoUploadSession) {
		// The row went while the part was stored: nothing will ever use
		// the folder this request may have made again.
		u.remove(dir)
		return store.ChunkAdded{}, false, ErrUploadGone
	}
	return added, stored+in.Size < s.TotalSize, err
}

// storedBytes is the size of every part in the session's chunk folder but
// index's own, recorded or not (ensureWithinDeclaredSize): another request
// may have stored a part it has not recorded yet, and a retried index
// replaces its part instead of adding to it. A missing folder holds none.
func (u *Uploads) storedBytes(id string, index int64) (int64, error) {
	dir, err := u.Data.Open(chunkFolder(id))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, sessionError("an upload's chunk folder", err, id)
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return 0, sessionError("an upload's chunk folder", err, id)
	}
	replaced := strconv.FormatInt(index, 10) + ".part"
	var total int64
	for _, e := range entries {
		if !e.Type().IsRegular() || e.Name() == replaced || !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // assembly or a cancel removed it meanwhile
		}
		if err != nil {
			return 0, sessionError("an upload's chunk part", err, id)
		}
		total += info.Size()
	}
	return total, nil
}

// Cancel is UploadController::cancel after its authorization: under the
// session's lock, the row is deleted first, and only when this call deleted
// it are files touched (D9): the chunk folder, and the assembled file
// unless a media row, trashed included, uses its path (Q5). A row already
// gone (an attach or another cancel took it) is ErrUploadGone and removes
// nothing. A file that cannot be removed is logged, not an error: PHP's
// local disk delete() returns false and the cancel still answers 204. Like
// StoreChunk, it ignores the request's end.
func (u *Uploads) Cancel(ctx context.Context, s store.UploadSession) error {
	ctx = context.WithoutCancel(ctx)
	if !sessionID(s.ID) {
		return fmt.Errorf("media: upload session id %q is not a UUID", s.ID)
	}
	unlock, err := u.Lock(ctx, s.ID)
	if err != nil {
		return err
	}
	defer unlock()
	var assembled store.Text
	var claimed, inUse bool
	err = u.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		if assembled, claimed, err = store.ClaimUploadSessionForCancel(tx.Context(), tx, s.ID); err != nil || !claimed {
			return err
		}
		if store.Truthy(assembled) {
			inUse, err = store.MediaPathInUse(tx.Context(), tx, assembled.V)
		}
		return err
	})
	if err != nil {
		return err
	}
	if !claimed {
		return ErrUploadGone
	}
	u.remove(chunkFolder(s.ID))
	if store.Truthy(assembled) && !inUse {
		u.remove("media/" + assembled.V)
	}
	return nil
}

// Waiting is the number of requests waiting for the session's lock. Only
// tests use it (web tests too, which cannot see this package's
// export_test.go), to know a request has reached the lock.
func (u *Uploads) Waiting(id string) int { return u.locks.waiting(id) }

// Lock takes the session's keyed mutex, as a chunk, a cancel and the
// cleanup do, waiting at most the lock wait; the returned func lets it go.
// A wait that runs out is an error (PHP's LockTimeoutException, a 500); one
// cut by ctx returns ctx's error. Tests hold it to make a request wait.
func (u *Uploads) Lock(ctx context.Context, id string) (unlock func(), err error) {
	wait := u.LockWait
	if wait <= 0 {
		wait = DefaultUploadLockWait
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	unlock, err = u.locks.lock(wctx, id)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, sessionError("an upload stayed locked by another request", fmt.Errorf("waited %s", wait), id)
	}
	return unlock, nil
}

// reopen takes back the chunk whose request ran an assembly that failed, so
// that a retry of it is accepted and assembles again (D146). A failure here
// leaves the upload to the cleanup, and the assembly's error is the one
// returned.
func (u *Uploads) reopen(ctx context.Context, id string, index int64) {
	unlock, err := u.Lock(ctx, id)
	if err == nil {
		defer unlock()
		err = u.DB.Write(ctx, func(tx *store.Tx) error {
			return store.RemoveChunkIndex(tx.Context(), tx, id, index, u.Now())
		})
	}
	if err != nil {
		u.logger().Warn("An upload could not be reopened after a failed assembly", "upload_id", id, "chunk_index", index, "error", err.Error())
	}
}

// remove removes a name under the data folder through Removals, logging a
// failure: as Flysystem's deleteDirectory, a failed removal does not fail
// the request.
func (u *Uploads) remove(name string) {
	if err := u.Removals.Remove(u.Data, name); err != nil {
		u.logger().Warn("An upload's files could not be removed", "name", name, "error", err.Error())
	}
}

func (u *Uploads) logger() *slog.Logger {
	if u.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return u.Logger
}

// sessionID reports whether id is a UUID in either case, as the route
// binding accepts, so it is safe in a path.
func sessionID(id string) bool {
	return len(id) == 36 && isUUID(strings.ToLower(id))
}

// chunkFolder is a session's chunk folder in the data folder.
func chunkFolder(id string) string { return "chunks/" + id }

// partName is the part of one index in the data folder.
func partName(id string, index int64) string {
	return chunkFolder(id) + "/" + strconv.FormatInt(index, 10) + ".part"
}
