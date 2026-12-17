package memories

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// FileRef is one media[] file of the request, spooled by the web layer.
type FileRef struct {
	Spooled    string // path under the data root: "tmp/" + validate.UploadedFile.SpoolName
	ClientName string // the client's file name; Create keeps what follows the last "/" or "\"
	ClientType string // the client's Content-Type
	Detected   string // media.Sniff of the contents
	Size       int64
}

// CreateInput is a validated POST /memories (StoreMemoryRequest), the
// lists in request order.
type CreateInput struct {
	UserID      int64
	Title       store.Text // NULL when absent
	Content     store.Text // raw input; Create runs sanitize.Memory
	MemoryDate  string     // the validated Y-m-d
	Uploads     []string   // upload session ids
	Files       []FileRef  // media[] files
	Clippings   []string   // after prepareForValidation dropped the empty rows
	ChildIDs    []int64    // (int) of each validated children[] value
	NewChildren []string
	TagIDs      []int64 // (int) of each validated tags[] value
	NewTags     []string
}

// ErrUploadNotFound is an upload id with no completed session of the
// signed-in user (attachUploadSessions' firstOrFail): a 404 for the whole
// request, with nothing written. Another user's session, an incomplete one,
// a case variant of the id and a session an earlier attach already took
// (D9: the same id twice in one request included) are all this error, so
// nothing leaks.
var ErrUploadNotFound = errors.New("memories: no completed upload session with that id for this user")

// The optimization job of a media row that needs it (OptimizeMedia: tries
// 2; architecture 8.1).
const (
	optimizeMediaJob      = "optimize_media"
	optimizeMediaAttempts = 2
)

type placedFile struct {
	ref  FileRef
	mime media.MimeType
	uuid string
	path string // relative to media/
}

// Create is the memories.store route: the memory, its uploads, files,
// clippings, children and tags, in one Write (D10).
//
// Every file is placed under media/uploads/ first (storeFile's putFileAs),
// named by a fresh UUID and the extension of its detected type (else of
// its client name). Then one Write stores, in PHP's order: the memory
// (content through sanitize.Memory, memory_date as validate.StoredDateTime
// stores it); each upload's media row (attachUploadSessions: the session
// must be the user's and completed, else ErrUploadNotFound; its type comes
// from its mime type exactly, so an alias is an error, as
// MimeType::mediaTypeFromMime throws; the session row is then deleted, D9);
// each file's media row, typed by media.Resolve; each clipping; the
// children (ChildIDs, then FindOrCreateChild of each new name, repeats
// attached once); the tags likewise with FindOrCreateTag. Uploads and files
// are each numbered from 0 (D62). A media row whose type needs optimizing
// is stored pending and its optimize_media job is queued in the same Write,
// so the job commits with the row (PHP dispatches it after its commit).
//
// When anything fails, a panic inside the Write included, every file placed
// so far is removed: no row points at it (PHP's afterRollBack delete).
func Create(ctx context.Context, d Deps, in CreateInput) (int64, error) {
	now := d.Now()
	date, ok := validate.StoredDateTime(in.MemoryDate)
	if !ok {
		return 0, fmt.Errorf("memories: memory_date %q is not a valid Y-m-d date", in.MemoryDate)
	}
	var content store.Text
	if in.Content.Valid {
		if h, ok := sanitize.Memory(in.Content.V); ok {
			content = store.NewText(h.String())
		}
	}

	var files []placedFile
	committed := false
	defer func() {
		if committed {
			return
		}
		for _, f := range files {
			if err := d.Removals.Remove(d.Data, "media/"+f.path); err != nil {
				d.logger().Warn("A placed upload could not be removed after its memory was not stored",
					"path", f.path, "error", err)
			}
		}
	}()
	for _, ref := range in.Files {
		mime, ok := media.Resolve(ref.Detected, ref.ClientType)
		if !ok {
			return 0, fmt.Errorf("memories: file of detected type %q is no supported format", ref.Detected)
		}
		id, err := secret.UUID4(d.Rand)
		if err != nil {
			return 0, err
		}
		ext := media.GuessExtension(ref.Detected)
		if ext == "" {
			ext = extension(clientBaseName(ref.ClientName))
		}
		path, err := media.Place(d.Data, ref.Spooled, now, id, ext)
		if err != nil {
			return 0, err
		}
		files = append(files, placedFile{ref: ref, mime: mime, uuid: id, path: path})
	}
	paths := make([]string, len(files))
	for i, f := range files {
		paths[i] = f.path
	}
	if err := media.SyncFolders(d.Data, paths); err != nil {
		return 0, err
	}

	var memoryID int64
	err := d.DB.Write(ctx, func(tx *store.Tx) error {
		c := tx.Context()
		var err error
		memoryID, err = store.CreateMemory(c, tx, store.NewMemory{
			UserID: in.UserID, Title: in.Title, Content: content, MemoryDate: store.NewText(date),
		}, now)
		if err != nil {
			return err
		}
		for order, uploadID := range in.Uploads {
			session, ok, err := store.CompletedUploadForUser(c, tx, uploadID, in.UserID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrUploadNotFound
			}
			typ, err := media.MediaTypeFromMime(session.MimeType)
			if err != nil {
				return err
			}
			if !session.Path.Valid {
				return fmt.Errorf("memories: upload session %s is completed but has no path", session.ID)
			}
			if err := addMedia(c, tx, store.NewMedia{
				MediableType: store.MediableMemory, MediableID: memoryID, Filename: fileName(session.Path.V),
				OriginalFilename: session.OriginalFilename, MimeType: session.MimeType, Size: session.TotalSize,
				Path: session.Path.V, Type: typ, Order: int64(order),
			}, now); err != nil {
				return err
			}
			// D9: the attach claims the session, so the same id again (in
			// this request or a later one) is a 404, and a cancel or the
			// cleanup, which delete the row before touching a file, find
			// nothing. One writer orders this Write with theirs.
			claimed, err := store.DeleteUploadSession(c, tx, session.ID)
			if err != nil {
				return err
			}
			if !claimed {
				return ErrUploadNotFound
			}
		}
		for order, f := range files {
			if err := addMedia(c, tx, store.NewMedia{
				MediableType: store.MediableMemory, MediableID: memoryID, Filename: f.uuid,
				OriginalFilename: clientBaseName(f.ref.ClientName), MimeType: f.mime.Value, Size: f.ref.Size,
				Path: f.path, Type: f.mime.MediaType, Order: int64(order),
			}, now); err != nil {
				return err
			}
		}
		if len(in.Clippings) > 0 {
			if err := store.AddClippings(c, tx, memoryID, in.Clippings, now); err != nil {
				return err
			}
		}
		childIDs := slices.Clone(in.ChildIDs)
		for _, name := range in.NewChildren {
			child, err := FindOrCreateChild(c, tx, name, now)
			if err != nil {
				return err
			}
			childIDs = append(childIDs, child.ID)
		}
		if childIDs = uniqueIDs(childIDs); len(childIDs) > 0 {
			if err := store.AttachChildren(c, tx, memoryID, childIDs, now); err != nil {
				return err
			}
		}
		tagIDs := slices.Clone(in.TagIDs)
		for _, name := range in.NewTags {
			tag, err := FindOrCreateTag(c, tx, name, now)
			if err != nil {
				return err
			}
			tagIDs = append(tagIDs, tag.ID)
		}
		if tagIDs = uniqueIDs(tagIDs); len(tagIDs) > 0 {
			if err := store.AttachTags(c, tx, memoryID, tagIDs, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	committed = true
	return memoryID, nil
}

// addMedia stores a media row, pending with its optimize_media job when its
// mime type needs optimizing (dispatchOptimizationIfNeeded), else complete.
func addMedia(ctx context.Context, tx *store.Tx, m store.NewMedia, now time.Time) error {
	optimize := media.NeedsOptimization(m.MimeType)
	m.Status = store.ProcessingComplete
	if optimize {
		m.Status = store.ProcessingPending
	}
	id, err := store.AddMedia(ctx, tx, m, now)
	if err != nil || !optimize {
		return err
	}
	return store.EnqueueJob(ctx, tx, optimizeMediaJob, fmt.Sprintf(`{"media_id":%d}`, id), optimizeMediaAttempts, now)
}

// uniqueIDs is Collection::unique() on ints: the first of each id, in
// order. A set keeps it linear, so a request with many ids costs no more
// than PHP's array_unique.
func uniqueIDs(ids []int64) []int64 {
	var out []int64
	seen := make(map[int64]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

// clientBaseName is Symfony's UploadedFile::getClientOriginalName: what
// follows the last "/" or "\" of the client's name.
func clientBaseName(name string) string {
	return name[strings.LastIndexAny(name, `/\`)+1:]
}

// extension is pathinfo($name, PATHINFO_EXTENSION) of a base name: what
// follows its last ".", "" without one.
func extension(base string) string {
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		return base[i+1:]
	}
	return ""
}

// fileName is pathinfo($path, PATHINFO_FILENAME): the base name (after the
// last "/", trailing slashes ignored) without its last ".ext".
func fileName(path string) string {
	path = strings.TrimRight(path, "/")
	base := path[strings.LastIndexByte(path, '/')+1:]
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		return base[:i]
	}
	return base
}
