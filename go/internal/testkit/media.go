package testkit

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
)

// Media and upload fixtures (phase 6). Files are written the way the app
// writes them: 0600 files in 0700 folders, media under data/media/ and
// chunk parts under data/chunks/<id>/, always through the data folder's
// roots.

// MediaMime sets the mime_type and original_filename. For a mime type that
// is a MimeType case, the media type and the path's extension follow the
// case; any other value (an unknown type a test serves) keeps them.
func MediaMime(mime, original string) MediaOption {
	return func(m *mediaSpec) {
		m.mime, m.original = mime, original
		if c, ok := media.Lookup(mime); ok {
			m.typ, m.ext = c.MediaType, c.Extension()
		}
	}
}

// MediaStatus sets processing_status.
func MediaStatus(s store.ProcessingStatus) MediaOption {
	return func(m *mediaSpec) { m.status = s }
}

// MediaFilename sets the filename column (default a fixed fake uuid), which
// the default path then uses too.
func MediaFilename(f string) MediaOption { return func(m *mediaSpec) { m.filename = f } }

// MediaPath sets the path column, relative to data/media.
func MediaPath(p string) MediaOption { return func(m *mediaSpec) { m.path = p } }

// MediaFile writes b as the row's file at its path under data/media, and
// stores len(b) as its size.
func MediaFile(b []byte) MediaOption {
	return func(m *mediaSpec) { m.file, m.hasFile = b, true }
}

// writeMediaFile writes b at rel under data/media.
func (a *App) writeMediaFile(t testing.TB, rel string, b []byte) {
	t.Helper()
	if dir := path.Dir(rel); dir != "." {
		if err := a.App.Media.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("testkit: media folder %s: %v", dir, err)
		}
	}
	if err := a.App.Media.WriteFile(rel, b, 0o600); err != nil {
		t.Fatalf("testkit: media file %s: %v", rel, err)
	}
}

// UploadOpts is the upload_sessions row CreateUploadSession writes, and
// the files that go with it.
type UploadOpts struct {
	UserID           int64  // required
	ID               string // default a fixed fake uuid
	OriginalFilename string // default "video.mp4"
	MimeType         string // default "video/mp4"
	TotalSize        int64  // default 5000000
	TotalChunks      int64  // default 3
	// Indices is received_chunk_indices, and its length received_chunks.
	Indices []int64
	// RawIndices, when set, is stored as received_chunk_indices instead
	// (rows from before D74 hold strings, `["0","1"]`); received_chunks is
	// its number of entries.
	RawIndices  string
	Path        string    // relative to data/media; "" is NULL
	File        []byte    // with Path: written there (nil writes no file)
	CompletedAt time.Time // zero: not completed
	CreatedAt   time.Time // default the clock's now; updated_at is the same
	// Chunks are parts written to data/chunks/<id>/<index>.part. The
	// folder is made whether or not there are any, as init makes it.
	Chunks map[int64][]byte
	// NoChunkFolder leaves data/chunks/<id>/ out (an imported session).
	NoChunkFolder bool
}

// UploadSession reads a session row; ok is false when it is gone.
func (a *App) UploadSession(t testing.TB, id string) (store.UploadSession, bool) {
	t.Helper()
	s, ok, err := store.UploadSessionByRouteKey(context.Background(), a.Store.Read(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s, ok
}

// CreateUploadSession writes an upload session and its files, and returns
// the row as stored.
func (a *App) CreateUploadSession(t testing.TB, o UploadOpts) store.UploadSession {
	t.Helper()
	if o.UserID == 0 {
		t.Fatal("testkit: CreateUploadSession needs a UserID")
	}
	if o.ID == "" {
		o.ID = fmt.Sprintf("0190a1b2-0000-7000-8000-%012d", a.nextFixture())
	}
	if o.OriginalFilename == "" {
		o.OriginalFilename = "video.mp4"
	}
	if o.MimeType == "" {
		o.MimeType = "video/mp4"
	}
	if o.TotalSize == 0 {
		o.TotalSize = 5000000
	}
	if o.TotalChunks == 0 {
		o.TotalChunks = 3
	}
	if o.CreatedAt.IsZero() {
		o.CreatedAt = a.clock.Now()
	}
	indices := o.RawIndices
	var received int64
	if indices != "" {
		var entries []json.RawMessage
		if err := json.Unmarshal([]byte(indices), &entries); err != nil {
			t.Fatalf("testkit: RawIndices %q: %v", indices, err)
		}
		received = int64(len(entries))
	} else {
		list := o.Indices
		if list == nil {
			list = []int64{}
		}
		b, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		indices, received = string(b), int64(len(list))
	}
	row := store.UploadSession{
		ID: o.ID, UserID: o.UserID, OriginalFilename: o.OriginalFilename, MimeType: o.MimeType,
		TotalSize: o.TotalSize, TotalChunks: o.TotalChunks, ReceivedChunks: received, ReceivedChunkIndices: indices,
		CreatedAt: store.NewText(store.FormatTime(o.CreatedAt)), UpdatedAt: store.NewText(store.FormatTime(o.CreatedAt)),
	}
	if o.Path != "" {
		row.Path = store.NewText(o.Path)
		if o.File != nil {
			a.writeMediaFile(t, o.Path, o.File)
		}
	} else if o.File != nil {
		t.Fatal("testkit: CreateUploadSession: File without Path")
	}
	if !o.CompletedAt.IsZero() {
		row.CompletedAt = store.NewText(store.FormatTime(o.CompletedAt))
	}
	if !o.NoChunkFolder {
		dir := "chunks/" + o.ID
		if err := a.App.Data.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("testkit: chunk folder %s: %v", dir, err)
		}
		for i, b := range o.Chunks {
			name := dir + "/" + strconv.FormatInt(i, 10) + ".part"
			if err := a.App.Data.WriteFile(name, b, 0o600); err != nil {
				t.Fatalf("testkit: chunk %s: %v", name, err)
			}
		}
	} else if len(o.Chunks) > 0 {
		t.Fatal("testkit: CreateUploadSession: Chunks with NoChunkFolder")
	}
	a.write(t, "CreateUploadSession", func(ctx context.Context, tx *store.Tx) error {
		return store.ImportUploadSession(ctx, tx, row)
	})
	got, ok, err := store.UploadSessionByRouteKey(context.Background(), a.Store.Read(), o.ID)
	if err != nil || !ok {
		t.Fatalf("testkit: upload session %s: %v (found %v)", o.ID, err, ok)
	}
	return got
}
