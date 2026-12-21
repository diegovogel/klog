package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Tests of `klog backup --media` (architecture 4.6). The backup runs as the
// CLI does, on the data folder of a testkit app standing in for the
// running server; afterBackupSnapshot acts as that server while the backup
// holds the removals lock.

// backupEnv is a CLI configuration on a's data folder.
func backupEnv(a *testkit.App) []string {
	return []string{
		"KLOG_URL=http://localhost",
		"KLOG_DATA_DIR=" + a.Config.DataDir,
		"KLOG_SECRET=" + testkit.Secret,
		"KLOG_MAIL_TRANSPORT=log",
	}
}

// duringBackup runs fn as afterBackupSnapshot for this test.
func duringBackup(t *testing.T, fn func()) {
	t.Helper()
	afterBackupSnapshot = fn
	t.Cleanup(func() { afterBackupSnapshot = func() {} })
}

// runMediaBackup runs `klog backup --media DEST` and returns DEST.
func runMediaBackup(t *testing.T, a *testkit.App) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "backup")
	code, out, errOut := run(t, backupEnv(a), "backup", "--media", dest)
	if code != 0 || !strings.HasPrefix(out, "Backed up ") || errOut != "" {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	return dest
}

// snapshotRows runs query on the backup's database and returns each row's
// columns as strings.
func snapshotRows(t *testing.T, dest, query string) [][]string {
	t.Helper()
	dsn, err := sqlite.Default.DSN(filepath.Join(dest, "klog.sqlite"), sqlite.Immutable)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Default.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			row[i] = v.String
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// requireMediaConsistent fails unless every media row of the snapshot has
// its file in the backup, and every index an upload session of the
// snapshot recorded has its part.
func requireMediaConsistent(t *testing.T, dest string) {
	t.Helper()
	for _, r := range snapshotRows(t, dest, "SELECT path FROM media") {
		if _, err := os.Stat(filepath.Join(dest, "media", r[0])); err != nil {
			t.Errorf("the snapshot names media/%s, which the backup lacks: %v", r[0], err)
		}
	}
	for _, r := range snapshotRows(t, dest, "SELECT id, received_chunk_indices FROM upload_sessions WHERE completed_at IS NULL") {
		var indices []int64
		if err := json.Unmarshal([]byte(r[1]), &indices); err != nil {
			t.Fatal(err)
		}
		for _, i := range indices {
			p := filepath.Join(dest, "chunks", r[0], strconv.FormatInt(i, 10)+".part")
			if _, err := os.Stat(p); err != nil {
				t.Errorf("the snapshot records chunk %d of %s, which the backup lacks: %v", i, r[0], err)
			}
		}
	}
}

func requireFile(t *testing.T, p string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s: %q, %v; want %q", p, got, err, want)
	}
}

func dataHas(t *testing.T, a *testkit.App, name string) bool {
	t.Helper()
	_, err := a.Data.Stat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func drain(t *testing.T, a *testkit.App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Removals.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

// testPNG is a small real PNG, which assembly's sniff accepts.
func testPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 32, 24))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestBackup_MediaConsistentWithSnapshot: a conversion commits and removes
// its original while the backup holds the lock. The removal is deferred,
// so the original the snapshot names is in the backup, and it goes once
// the backup lets go.
func TestBackup_MediaConsistentWithSnapshot(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	heic := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaMime("image/heic", "photo.heic"),
		testkit.MediaStatus(store.ProcessingProcessing), testkit.MediaFile([]byte("heic-original")))
	jpeg := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFilename("0190a1b2-0000-7000-8000-00000000aaaa"),
		testkit.MediaFile([]byte("jpeg-kept")))
	converted := strings.TrimSuffix(heic.Path, ".heic") + ".jpg"

	duringBackup(t, func() {
		if err := a.Media.WriteFile(converted, []byte("converted"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := store.FinishImageConversion(context.Background(), tx, heic.ID, converted, 9, time.Now())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := a.Removals.Remove(a.Data, "media/"+heic.Path); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("the removal waited %v for the backup", d)
		}
		if !dataHas(t, a, "media/"+heic.Path) {
			t.Error("the original went while the backup held the lock")
		}
	})
	dest := runMediaBackup(t, a)

	if got := snapshotRows(t, dest, "SELECT path FROM media WHERE id = "+strconv.FormatInt(heic.ID, 10)); len(got) != 1 || got[0][0] != heic.Path {
		t.Fatalf("the snapshot's row: %v, want the original %s", got, heic.Path)
	}
	requireMediaConsistent(t, dest)
	requireFile(t, filepath.Join(dest, "media", heic.Path), []byte("heic-original"))
	requireFile(t, filepath.Join(dest, "media", jpeg.Path), []byte("jpeg-kept"))

	drain(t, a)
	if dataHas(t, a, "media/"+heic.Path) {
		t.Error("the original is still there after the backup let go")
	}
	if !dataHas(t, a, "media/"+converted) {
		t.Error("the converted file is gone")
	}
}

// TestBackup_ChunksConsistentWithSnapshot: during the backup a chunk
// arrives for one session, and the last chunk of another completes it,
// whose assembly removes the chunk folder. Every index the snapshot
// records has its part in the backup; the folder goes after the backup.
func TestBackup_ChunksConsistentWithSnapshot(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "uploader@example.com", store.RoleMember)
	pic := testPNG(t)
	third := len(pic) / 3
	parts := [][]byte{pic[:third], pic[third : 2*third], pic[2*third:]}
	assembling := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "pic.png", MimeType: "image/png", TotalSize: int64(len(pic)),
		Indices: []int64{0, 1}, Chunks: map[int64][]byte{0: parts[0], 1: parts[1]},
	})
	arriving := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "pic.png", MimeType: "image/png", TotalSize: int64(len(pic)), TotalChunks: 2,
	})

	storeChunk := func(s store.UploadSession, index int64, b []byte) media.ChunkResult {
		t.Helper()
		if err := a.Data.MkdirAll("tmp/backup-test", 0o700); err != nil {
			t.Fatal(err)
		}
		spooled := "tmp/backup-test/" + s.ID + "-" + strconv.FormatInt(index, 10)
		if err := a.Data.WriteFile(spooled, b, 0o600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		res, err := a.Uploads.StoreChunk(context.Background(), media.ChunkInput{Session: s, Index: index, Spooled: spooled, Size: int64(len(b))})
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("the chunk waited %v for the backup", d)
		}
		return res
	}
	duringBackup(t, func() {
		storeChunk(arriving, 0, parts[0])
		if res := storeChunk(assembling, 2, parts[2]); !res.Complete {
			t.Fatalf("the last chunk did not complete the upload: %+v", res)
		}
		if !dataHas(t, a, "chunks/"+assembling.ID) {
			t.Error("the chunk folder went while the backup held the lock")
		}
	})
	dest := runMediaBackup(t, a)

	if got := snapshotRows(t, dest, "SELECT received_chunk_indices, completed_at FROM upload_sessions WHERE id = '"+assembling.ID+"'"); len(got) != 1 || got[0][0] != "[0,1]" || got[0][1] != "" {
		t.Fatalf("the snapshot's session: %v", got)
	}
	requireMediaConsistent(t, dest)
	requireFile(t, filepath.Join(dest, "chunks", assembling.ID, "0.part"), parts[0])
	requireFile(t, filepath.Join(dest, "chunks", assembling.ID, "1.part"), parts[1])

	drain(t, a)
	if dataHas(t, a, "chunks/"+assembling.ID) {
		t.Error("the chunk folder is still there after the backup let go")
	}
	s, ok, err := store.UploadSessionByRouteKey(context.Background(), a.Store.Read(), assembling.ID)
	if err != nil || !ok || !s.Path.Valid || !dataHas(t, a, "media/"+s.Path.V) {
		t.Fatalf("the assembled upload: %+v, %v, %v", s, ok, err)
	}
}

// TestBackup_RemovalDeferredUntilLockReleased: a cancel request during
// the backup answers at once; its file stays until the backup lets go,
// and the backup holds it, as the snapshot still names the session.
func TestBackup_RemovalDeferredUntilLockReleased(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "uploader@example.com", store.RoleMember)
	const assembled = "uploads/2026/01/0190a1b2-0000-7000-8000-0000000000aa.png"
	s := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "pic.png", MimeType: "image/png", TotalSize: 6, TotalChunks: 1,
		Indices: []int64{0}, Path: assembled, File: []byte("pic-ok"), CompletedAt: time.Now(),
	})
	cl := a.Client(t).ActingAs(u)
	duringBackup(t, func() {
		start := time.Now()
		cl.DeleteJSON("/uploads/" + s.ID).Status(http.StatusNoContent)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("the cancel waited %v for the backup", d)
		}
		if !dataHas(t, a, "media/"+assembled) {
			t.Error("the file went while the backup held the lock")
		}
		if p := a.Removals.Pending(); len(p) == 0 {
			t.Error("no removal was deferred")
		}
	})
	dest := runMediaBackup(t, a)

	if got := snapshotRows(t, dest, "SELECT path FROM upload_sessions WHERE id = '"+s.ID+"'"); len(got) != 1 || got[0][0] != assembled {
		t.Fatalf("the snapshot's session: %v", got)
	}
	requireFile(t, filepath.Join(dest, "media", assembled), []byte("pic-ok"))
	drain(t, a)
	if dataHas(t, a, "media/"+assembled) {
		t.Error("the file is still there after the backup let go")
	}
}

// TestBackup_UploadDuringBackup: a 20-chunk upload goes on through HTTP
// while the backup holds the lock. Every chunk answers 200 without waiting
// for the backup, the file is complete, the chunk folder goes afterwards,
// and the backup holds the parts the snapshot records.
func TestBackup_UploadDuringBackup(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "uploader@example.com", store.RoleMember)
	cl := a.Client(t).ActingAs(u)
	pic := testPNG(t)
	const chunks = 20
	size := len(pic) / chunks
	if size < 1 {
		t.Fatalf("a %d byte picture cannot make %d chunks", len(pic), chunks)
	}
	part := func(i int) []byte {
		if i == chunks-1 {
			return pic[i*size:]
		}
		return pic[i*size : (i+1)*size]
	}
	var init struct {
		UploadID string `json:"upload_id"`
	}
	res := cl.PostJSON("/uploads/init", map[string]any{
		"original_filename": "pic.png", "mime_type": "image/png", "total_size": len(pic), "total_chunks": chunks,
	}).Status(http.StatusCreated)
	if err := json.Unmarshal(res.Body, &init); err != nil {
		t.Fatal(err)
	}
	send := func(i int) {
		t.Helper()
		start := time.Now()
		cl.PostChunk("/uploads/"+init.UploadID+"/chunk", strconv.Itoa(i), part(i)).Status(http.StatusOK)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("chunk %d waited %v", i, d)
		}
	}
	for i := range chunks / 2 {
		send(i)
	}
	duringBackup(t, func() {
		for i := chunks / 2; i < chunks; i++ {
			send(i)
		}
		if !dataHas(t, a, "chunks/"+init.UploadID) {
			t.Error("the chunk folder went while the backup held the lock")
		}
	})
	dest := runMediaBackup(t, a)

	requireMediaConsistent(t, dest)
	s, ok, err := store.UploadSessionByRouteKey(context.Background(), a.Store.Read(), init.UploadID)
	if err != nil || !ok || !s.Path.Valid {
		t.Fatalf("the upload after the backup: %+v, %v, %v", s, ok, err)
	}
	requireFile(t, filepath.Join(a.Config.DataDir, "media", s.Path.V), pic)
	drain(t, a)
	if dataHas(t, a, "chunks/"+init.UploadID) {
		t.Error("the chunk folder is still there after the backup let go")
	}
}

// TestBackup_WaitsForARemovalBeforeTheSnapshot: a removal holding the
// lock shared keeps the backup from taking its snapshot, or the snapshot
// could name a file that removal is about to take.
func TestBackup_WaitsForARemovalBeforeTheSnapshot(t *testing.T) {
	a := testkit.New(t)
	release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, true)
	if err != nil || !ok {
		t.Fatalf("the shared lock: %v, %v", ok, err)
	}
	t.Cleanup(release) // a second release does nothing
	parent := t.TempDir()
	dest := filepath.Join(parent, "backup")
	done := make(chan string, 1)
	go func() {
		var out, errOut bytes.Buffer
		code := Main(context.Background(), []string{"backup", "--media", dest},
			IO{In: strings.NewReader(""), Out: &out, Err: &errOut, Env: backupEnv(a)})
		done <- strconv.Itoa(code) + " " + errOut.String()
	}()
	var tmp []string
	for end := time.Now().Add(10 * time.Second); len(tmp) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		tmp, _ = filepath.Glob(filepath.Join(parent, ".klog-backup-*"))
	}
	if len(tmp) != 1 {
		t.Fatalf("temporary folders %v", tmp)
	}
	// A snapshot of this database takes a few milliseconds.
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(tmp[0], "klog.sqlite")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the snapshot was taken while a removal held the lock: %v", err)
	}
	select {
	case got := <-done:
		t.Fatalf("the backup ended while a removal held the lock: %s", got)
	default:
	}
	release()
	select {
	case got := <-done:
		if got != "0 " {
			t.Errorf("the backup after the lock was free: %s", got)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the backup did not end once the lock was free")
	}
}

// TestBackup_HoldsTheLockWhileItCopies: no removal can take the lock while
// a file of either folder is being copied, and one can once the backup is
// done.
func TestBackup_HoldsTheLockWhileItCopies(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFile([]byte("jpeg")))
	u := a.CreateUser(t, "uploader@example.com", store.RoleMember)
	a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, Indices: []int64{0}, Chunks: map[int64][]byte{0: []byte("part")}})
	free := func() bool {
		release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, true)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			release()
		}
		return ok
	}
	linked := 0
	stubLink(t, func(from, to string) error {
		if free() {
			t.Errorf("a removal could run while %s was being copied", from)
		}
		linked++
		return os.Link(from, to)
	})
	runMediaBackup(t, a)
	if linked != 2 {
		t.Errorf("%d files copied, want the media file and the chunk", linked)
	}
	if !free() {
		t.Error("the backup left the lock held")
	}
}

// stubLink replaces linkFile for this test.
func stubLink(t *testing.T, fn func(from, to string) error) {
	t.Helper()
	linkFile = fn
	t.Cleanup(func() { linkFile = os.Link })
}

// TestBackup_SkipsAFileThatVanished: a file gone between the listing and
// its copy (an assembly's .part, renamed) is left out, not an error.
func TestBackup_SkipsAFileThatVanished(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	md := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFile([]byte("jpeg")))
	if err := a.Media.WriteFile("uploads/gone.part", []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	stubLink(t, func(from, to string) error {
		if strings.HasSuffix(from, "gone.part") {
			return &os.LinkError{Op: "link", Old: from, New: to, Err: syscall.ENOENT}
		}
		return os.Link(from, to)
	})
	dest := filepath.Join(t.TempDir(), "backup")
	code, out, errOut := run(t, backupEnv(a), "backup", "--media", dest)
	if code != 0 || !strings.Contains(out, " 1 media files") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	requireFile(t, filepath.Join(dest, "media", md.Path), []byte("jpeg"))
}

// TestBackup_CancelledCopyLeavesNothing: a backup stopped during the copy
// fails and leaves neither DEST nor its temporary folder, and no lock.
func TestBackup_CancelledCopyLeavesNothing(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	for range 3 {
		a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFile([]byte("jpeg")))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	linked := 0
	stubLink(t, func(from, to string) error {
		linked++
		cancel()
		return os.Link(from, to)
	})
	parent := t.TempDir()
	_, err := backupWithMedia(ctx, a.Config.DataDir, a.Config.DatabasePath(), filepath.Join(parent, "backup"))
	if !errors.Is(err, context.Canceled) || linked != 1 {
		t.Errorf("error %v after %d files, want the cancel after the first", err, linked)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Errorf("a cancelled backup left %v (%v)", entries, err)
	}
	release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, false)
	if err != nil || !ok {
		t.Fatalf("a cancelled backup left the lock held: %v, %v", ok, err)
	}
	release()
}

// TestBackup_DestSpellings: DEST is taken as the kernel reads it, with a
// trailing slash or relative to a working folder reached through a symlink.
func TestBackup_DestSpellings(t *testing.T) {
	a := testkit.New(t)
	if err := a.Data.MkdirAll("media/uploads", 0o700); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	t.Chdir(work)
	for dest, made := range map[string]string{
		filepath.Join(work, "slash") + "/": "slash",
		"relative//":                       "relative",
		"plain":                            "plain",
	} {
		code, _, errOut := run(t, backupEnv(a), "backup", "--media", dest)
		if code != 0 {
			t.Errorf("DEST %s: exit %d, %q", dest, code, errOut)
		}
		if _, err := os.Stat(filepath.Join(work, made, "klog.sqlite")); err != nil {
			t.Errorf("DEST %s: %v", dest, err)
		}
		code, _, errOut = run(t, backupEnv(a), "backup", "--media", dest)
		if code != 1 || !strings.Contains(errOut, "already exists") {
			t.Errorf("DEST %s again: exit %d, %q", dest, code, errOut)
		}
	}
	for _, dest := range []string{"/", ".", ".."} {
		code, _, errOut := run(t, backupEnv(a), "backup", "--media", dest)
		if code != 1 || !strings.Contains(errOut, "already exists") {
			t.Errorf("DEST %s: exit %d, %q", dest, code, errOut)
		}
	}
	code, _, errOut := run(t, backupEnv(a), "backup", "--media", "")
	if code != 1 || !strings.Contains(errOut, "DEST is empty") {
		t.Errorf("an empty DEST: exit %d, %q", code, errOut)
	}

	// alias is data/media/uploads: a name in it, or in the folder above it,
	// is inside data/media/.
	alias := filepath.Join(work, "alias")
	if err := os.Symlink(filepath.Join(a.Config.DataDir, "media", "uploads"), alias); err != nil {
		t.Fatal(err)
	}
	refused := func(dest string) {
		t.Helper()
		code, _, errOut := run(t, backupEnv(a), "backup", "--media", dest)
		if code != 1 || !strings.Contains(errOut, "which the backup copies") {
			t.Errorf("DEST %s: exit %d, %.300q", dest, code, errOut)
		}
	}
	refused("alias/../beside")
	refused(alias + "/../beside")
	t.Chdir(alias)
	refused("inside")
	refused("../beside")
}

// TestBackup_MediaLayoutAndModes: DEST is a new 0700 folder holding the
// database and the two folders, empty ones included; a file is a hard
// link on the same file system.
func TestBackup_MediaLayoutAndModes(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	md := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFile([]byte("jpeg")))
	dest := runMediaBackup(t, a)
	for _, p := range []string{dest, filepath.Join(dest, "media"), filepath.Join(dest, "chunks")} {
		st, err := os.Stat(p)
		if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", p, st, err)
		}
	}
	if v, err := store.SchemaVersion(context.Background(), filepath.Join(dest, "klog.sqlite"), sqlite.Default); err != nil || v < 1 {
		t.Errorf("the snapshot's schema: %d, %v", v, err)
	}
	src, err := a.Media.Stat(md.Path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(filepath.Join(dest, "media", md.Path))
	if err != nil || !os.SameFile(src, got) {
		t.Errorf("the backup's file is not a hard link to the data folder's: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(dest))
	if err != nil || len(entries) != 1 {
		t.Errorf("DEST's folder holds %v (%v), want DEST alone", entries, err)
	}
}

// TestBackup_MediaCopiesWhenItCannotLink: on another file system (EXDEV)
// each file is copied, 0600, with its bytes.
func TestBackup_MediaCopiesWhenItCannotLink(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	md := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFile([]byte("jpeg-bytes")))
	u := a.CreateUser(t, "uploader@example.com", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, Indices: []int64{0}, Chunks: map[int64][]byte{0: []byte("part")}})
	linkFile = func(string, string) error { return &os.LinkError{Op: "link", Err: syscall.EXDEV} }
	t.Cleanup(func() { linkFile = os.Link })
	dest := runMediaBackup(t, a)
	for p, want := range map[string]string{
		filepath.Join(dest, "media", md.Path):         "jpeg-bytes",
		filepath.Join(dest, "chunks", s.ID, "0.part"): "part",
	} {
		requireFile(t, p, []byte(want))
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", p, st, err)
		}
	}
}

// TestBackup_MediaRefusals: an existing DEST is never replaced, and a
// failed backup leaves neither DEST nor its temporary folder.
func TestBackup_MediaRefusals(t *testing.T) {
	a := testkit.New(t)
	existing := t.TempDir()
	code, _, errOut := run(t, backupEnv(a), "backup", "--media", existing)
	if code != 1 || !strings.Contains(errOut, "already exists") {
		t.Errorf("an existing DEST: exit %d, %q", code, errOut)
	}

	if err := a.Data.MkdirAll("media/uploads", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.Data.Symlink("/etc/hosts", "media/uploads/link.jpg"); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	dest := filepath.Join(parent, "backup")
	code, _, errOut = run(t, backupEnv(a), "backup", "--media", dest)
	if code != 1 || !strings.Contains(errOut, "media/uploads/link.jpg is not a regular file or folder") {
		t.Errorf("a symlink under media/: exit %d, %q", code, errOut)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Errorf("a failed backup left %v (%v)", entries, err)
	}

	// Inside a folder it copies, directly or through a symlink, the backup
	// would copy itself without end.
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(filepath.Join(a.Config.DataDir, "media"), alias); err != nil {
		t.Fatal(err)
	}
	for _, dest := range []string{
		filepath.Join(a.Config.DataDir, "media", "backup"),
		filepath.Join(a.Config.DataDir, "media", "uploads", "backup"),
		filepath.Join(alias, "backup"),
	} {
		code, _, errOut = run(t, backupEnv(a), "backup", "--media", dest)
		if code != 1 || !strings.Contains(errOut, "which the backup copies") {
			t.Errorf("DEST %s: exit %d, %.300q", dest, code, errOut)
		}
	}

	code, _, errOut = run(t, backupEnv(a), "backup", "--media")
	if code != 2 || !strings.Contains(errOut, "usage:") {
		t.Errorf("no DEST: exit %d, %q", code, errOut)
	}
}
