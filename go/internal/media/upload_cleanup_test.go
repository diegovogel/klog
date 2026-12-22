package media_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/UploadCleanupTest.php, and Go tests of
// Uploads.Cleanup (architecture 9.3, D9).

// cleanup runs the upload cleanup with the configured session TTL, as the
// 03:00 schedule will (phase 10).
func cleanup(t testing.TB, a *testkit.App) media.CleanupReport {
	t.Helper()
	r, err := a.App.Uploads.Cleanup(context.Background(), a.Config.Uploads.SessionTTL)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// completedUploadWithFile is createCompletedUploadWithFile: a completed
// session of a new user whose assembled file is on disk.
func completedUploadWithFile(t *testing.T, a *testkit.App, completedDaysAgo int, path string) store.UploadSession {
	t.Helper()
	u := a.CreateUser(t, strings.ReplaceAll(path, "/", "-")+"@example.test", store.RoleMember)
	return a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: u.ID, OriginalFilename: "done.jpg", MimeType: "image/jpeg", TotalSize: 14, TotalChunks: 1,
		Indices: []int64{0}, CompletedAt: a.Clock().Now().AddDate(0, 0, -completedDaysAgo), Path: path,
		File: []byte("assembled file"),
	})
}

// imageMedia is Media::factory()->image()->create(['path' => $path]): a
// media row of a new memory using path.
func imageMedia(t *testing.T, a *testkit.App, path string, opts ...testkit.MediaOption) store.Media {
	t.Helper()
	m := a.CreateMemory(t)
	return a.CreateMedia(t, store.MediableMemory, m.ID, append([]testkit.MediaOption{testkit.MediaPath(path)}, opts...)...)
}

func TestUploadCleanup_UploadCleanup_DeletesIncompleteSessionsOlderThanTheConfiguredTTL(t *testing.T) {
	a, user := upApp(t)
	old := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: user.ID, OriginalFilename: "old.mp4", MimeType: "video/mp4", TotalSize: 5000000, TotalChunks: 3,
		Indices: []int64{0}, CreatedAt: a.Clock().Now().Add(-25 * time.Hour), Chunks: map[int64][]byte{0: []byte("data")},
	})

	cleanup(t, a)

	if _, ok := a.UploadSession(t, old.ID); ok {
		t.Error("the session is still there")
	}
	if exists(t, a, "chunks/"+old.ID+"/0.part") {
		t.Error("its chunk is still there")
	}
}

func TestUploadCleanup_UploadCleanup_PreservesIncompleteSessionsNewerThanTheConfiguredTTL(t *testing.T) {
	a, user := upApp(t)
	recent := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: user.ID, OriginalFilename: "recent.mp4", MimeType: "video/mp4", TotalSize: 5000000, TotalChunks: 3,
		Indices: []int64{0}, Chunks: map[int64][]byte{0: []byte("data")},
	})

	cleanup(t, a)

	if _, ok := a.UploadSession(t, recent.ID); !ok {
		t.Error("the session was deleted")
	}
	if !exists(t, a, "chunks/"+recent.ID+"/0.part") {
		t.Error("its chunk was removed")
	}
}

func TestUploadCleanup_UploadCleanup_DeletesCompletedSessionsOlderThan7Days(t *testing.T) {
	a, user := upApp(t)
	old := a.CreateUploadSession(t, testkit.UploadOpts{
		UserID: user.ID, OriginalFilename: "done.jpg", MimeType: "image/jpeg", TotalSize: 5000, TotalChunks: 1,
		Indices: []int64{0}, CompletedAt: a.Clock().Now().AddDate(0, 0, -8), Path: "uploads/2026/03/test.jpg",
	})

	cleanup(t, a)

	if _, ok := a.UploadSession(t, old.ID); ok {
		t.Error("the session is still there")
	}
}

func TestUploadCleanup_UploadCleanup_DeletesTheFileOfACompletedSessionNoMediaRowUses(t *testing.T) {
	a := testkit.New(t)
	s := completedUploadWithFile(t, a, 8, "uploads/2026/03/orphan.jpg")

	cleanup(t, a)

	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there")
	}
	if exists(t, a, "media/uploads/2026/03/orphan.jpg") {
		t.Error("the file is still there")
	}
}

func TestUploadCleanup_UploadCleanup_KeepsTheFileOfACompletedSessionAMediaRowStillUses(t *testing.T) {
	a := testkit.New(t)
	s := completedUploadWithFile(t, a, 8, "uploads/2026/03/attached.jpg")
	m := imageMedia(t, a, "uploads/2026/03/attached.jpg")

	r := cleanup(t, a)

	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there")
	}
	if _, ok, err := store.MediaByID(context.Background(), a.Store.Read(), m.ID); err != nil || !ok {
		t.Errorf("the media row is gone: %v", err)
	}
	if !exists(t, a, "media/uploads/2026/03/attached.jpg") {
		t.Error("the file was removed")
	}
	if r != (media.CleanupReport{Deleted: 1, KeptFiles: 1}) {
		t.Errorf("report %+v", r)
	}
}

func TestUploadCleanup_UploadCleanup_KeepsTheFileOfACompletedSessionASoftDeletedMediaRowUses(t *testing.T) {
	a := testkit.New(t)
	s := completedUploadWithFile(t, a, 8, "uploads/2026/03/trashed.jpg")
	m := imageMedia(t, a, "uploads/2026/03/trashed.jpg", testkit.MediaTrashed())

	cleanup(t, a)

	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there")
	}
	got, ok, err := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), m.ID)
	if err != nil || !ok || !got.DeletedAt.Valid {
		t.Errorf("the trashed media row: %+v, found %v, %v", got, ok, err)
	}
	if !exists(t, a, "media/uploads/2026/03/trashed.jpg") {
		t.Error("the file was removed")
	}
}

func TestUploadCleanup_UploadCleanup_KeepsACompletedSessionNewerThan7DaysAndItsFile(t *testing.T) {
	a := testkit.New(t)
	s := completedUploadWithFile(t, a, 6, "uploads/2026/03/recent.jpg")

	cleanup(t, a)

	if _, ok := a.UploadSession(t, s.ID); !ok {
		t.Error("the session was deleted")
	}
	if !exists(t, a, "media/uploads/2026/03/recent.jpg") {
		t.Error("the file was removed")
	}
}

// TestCleanup_ExpiryIsStrict: a session exactly at either limit is kept
// (created_at and completed_at compare with <), one second past it goes.
func TestCleanup_ExpiryIsStrict(t *testing.T) {
	a, user := upApp(t)
	now := a.Clock().Now()
	ttl := a.Config.Uploads.SessionTTL
	atTTL := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: now.Add(-ttl)})
	pastTTL := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: now.Add(-ttl - time.Second)})
	// An old incomplete session's age counts from created_at only.
	oldButNew := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: now.Add(-ttl - time.Hour)})
	execSQL(t, a, `UPDATE upload_sessions SET updated_at = ? WHERE id = ?`, store.FormatTime(now), oldButNew.ID)
	at7 := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CompletedAt: now.Add(-media.CompletedUploadTTL),
		CreatedAt: now.AddDate(0, 0, -30), Path: "uploads/2026/01/at7.jpg", File: []byte("x")})
	past7 := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CompletedAt: now.Add(-media.CompletedUploadTTL - time.Second),
		CreatedAt: now.AddDate(0, 0, -30), Path: "uploads/2026/01/past7.jpg", File: []byte("x")})

	if r := cleanup(t, a); r.Deleted != 3 {
		t.Errorf("report %+v, want 3 deleted", r)
	}
	for _, c := range []struct {
		s    store.UploadSession
		kept bool
	}{{atTTL, true}, {pastTTL, false}, {oldButNew, false}, {at7, true}, {past7, false}} {
		if _, ok := a.UploadSession(t, c.s.ID); ok != c.kept {
			t.Errorf("session created %s, completed %s: kept %v, want %v", c.s.CreatedAt.V, c.s.CompletedAt.V, ok, c.kept)
		}
	}
	if !exists(t, a, "media/uploads/2026/01/at7.jpg") || exists(t, a, "media/uploads/2026/01/past7.jpg") {
		t.Error("the files do not follow their sessions")
	}
}

// TestCleanup_CompletedSessionSweepsChunkFolder: a completed session's
// chunk folder goes with it (deleteFiles always deletes it), which also
// collects an assembly's folder removal a crash dropped from the deferred
// queue.
func TestCleanup_CompletedSessionSweepsChunkFolder(t *testing.T) {
	a, user := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, TotalSize: 4, TotalChunks: 1, Indices: []int64{0},
		CompletedAt: a.Clock().Now().AddDate(0, 0, -8), Path: "uploads/2026/01/done.mp4", File: []byte("done"),
		Chunks: map[int64][]byte{0: []byte("done")}})

	cleanup(t, a)

	if exists(t, a, "chunks/"+s.ID) {
		t.Error("the chunk folder is still there")
	}
	if exists(t, a, "media/uploads/2026/01/done.mp4") {
		t.Error("the assembled file is still there")
	}
}

// TestCleanup_WalksEveryPage: deleting while walking skips nothing, the
// reason PHP walks with eachById and not each.
func TestCleanup_WalksEveryPage(t *testing.T) {
	defer media.SetCleanupPage(2)()
	a, user := upApp(t)
	old := a.Clock().Now().Add(-48 * time.Hour)
	var ids []string
	for range 7 {
		ids = append(ids, a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: old}).ID)
	}
	kept := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID})

	if r := cleanup(t, a); r.Deleted != 7 {
		t.Errorf("report %+v, want 7 deleted", r)
	}
	for _, id := range ids {
		if _, ok := a.UploadSession(t, id); ok {
			t.Errorf("session %s is still there", id)
		}
		if exists(t, a, "chunks/"+id) {
			t.Errorf("chunk folder of %s is still there", id)
		}
	}
	if _, ok := a.UploadSession(t, kept.ID); !ok {
		t.Error("the recent session was deleted")
	}
}

// TestCleanup_SkipsASessionBeingAssembled: the chunk that completed a set
// holds the assembling marker while it assembles outside the lock; the
// cleanup leaves that session and its parts for the next run, and takes it
// once the marker is gone.
func TestCleanup_SkipsASessionBeingAssembled(t *testing.T) {
	a, user := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, TotalSize: 4, TotalChunks: 1, Indices: []int64{0},
		CreatedAt: a.Clock().Now().Add(-48 * time.Hour), Chunks: map[int64][]byte{0: []byte("data")}})
	now := a.Clock().Now()
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.AddKV(tx.Context(), tx, store.UploadAssemblingKey(s.ID), "1", now.Add(10*time.Minute), now)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if r := cleanup(t, a); r != (media.CleanupReport{Skipped: 1}) {
		t.Errorf("report %+v", r)
	}
	if _, ok := a.UploadSession(t, s.ID); !ok || !exists(t, a, "chunks/"+s.ID+"/0.part") {
		t.Error("the session being assembled was cleaned up")
	}
	if !strings.Contains(a.Logs(), "being assembled was left for the next cleanup") {
		t.Errorf("no warning logged:\n%s", a.Logs())
	}

	a.Clock().Advance(11 * time.Minute)
	if r := cleanup(t, a); r.Deleted != 1 {
		t.Errorf("after the marker expired: report %+v", r)
	}
	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there after the marker expired")
	}
}

// TestCleanup_SkipsALockedSession: a session whose lock stays held for the
// whole lock wait (a chunk being stored) is left for the next run with a
// warning; the others are still cleaned.
func TestCleanup_SkipsALockedSession(t *testing.T) {
	a, user := upApp(t)
	a.App.Uploads.LockWait = 50 * time.Millisecond
	old := a.Clock().Now().Add(-48 * time.Hour)
	held := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: old})
	free := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: old})
	unlock, err := a.App.Uploads.Lock(context.Background(), held.ID)
	if err != nil {
		t.Fatal(err)
	}

	r := cleanup(t, a)
	unlock()

	if r != (media.CleanupReport{Deleted: 1, Skipped: 1}) {
		t.Errorf("report %+v", r)
	}
	if _, ok := a.UploadSession(t, held.ID); !ok {
		t.Error("the locked session was deleted")
	}
	if _, ok := a.UploadSession(t, free.ID); ok {
		t.Error("the free session is still there")
	}
	if !strings.Contains(a.Logs(), "An expired upload session was left for the next cleanup") {
		t.Errorf("no warning logged:\n%s", a.Logs())
	}
	if n := a.App.Uploads.LockedKeys(); n != 0 {
		t.Errorf("%d session locks left", n)
	}
}

// TestCleanup_StopsWhenCtxEnds: a cleanup cut while waiting for a lock
// returns ctx's error and deletes nothing more.
func TestCleanup_StopsWhenCtxEnds(t *testing.T) {
	a, user := upApp(t)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: a.Clock().Now().Add(-48 * time.Hour)})
	unlock, err := a.App.Uploads.Lock(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err = a.App.Uploads.Cleanup(ctx, a.Config.Uploads.SessionTTL)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err %v, want the ctx's deadline", err)
	}
	if _, ok := a.UploadSession(t, s.ID); !ok {
		t.Error("the session was deleted")
	}
}

// TestCleanup_UnsafeNamesTouchNoFile: an imported row whose id is not a
// UUID loses its row only, and one whose path leaves media/ keeps the file
// it names; both are logged.
func TestCleanup_UnsafeNamesTouchNoFile(t *testing.T) {
	a, user := upApp(t)
	old := a.Clock().Now().AddDate(0, 0, -8)
	if err := a.App.Data.MkdirAll("chunks/not-a-uuid", 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := store.NewText(store.FormatTime(old))
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.ImportUploadSession(tx.Context(), tx, store.UploadSession{ID: "not-a-uuid", UserID: user.ID,
			OriginalFilename: "x.jpg", MimeType: "image/jpeg", TotalSize: 1, TotalChunks: 1, ReceivedChunks: 1,
			ReceivedChunkIndices: "[0]", Path: store.NewText("../outside.jpg"), CompletedAt: stamp, CreatedAt: stamp, UpdatedAt: stamp})
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.App.Data.WriteFile("outside.jpg", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if r := cleanup(t, a); r.Deleted != 1 {
		t.Errorf("report %+v", r)
	}
	if _, ok := a.UploadSession(t, "not-a-uuid"); ok {
		t.Error("the row is still there")
	}
	if !exists(t, a, "chunks/not-a-uuid") || !exists(t, a, "outside.jpg") {
		t.Error("a file outside the session's own names was removed")
	}
	for _, want := range []string{"id is not a UUID", "An upload's files could not be removed"} {
		if !strings.Contains(a.Logs(), want) {
			t.Errorf("no %q logged:\n%s", want, a.Logs())
		}
	}
}

// TestCleanup_DeferredWhileBackupHolds: a backup holding the removals lock
// does not hold the cleanup up; the files go once it releases it.
func TestCleanup_DeferredWhileBackupHolds(t *testing.T) {
	a := testkit.New(t)
	s := completedUploadWithFile(t, a, 8, "uploads/2026/03/orphan.jpg")
	release, err := config.Flock(context.Background(), a.App.Data, config.FileRemovalsLock, false, config.LockRetry)
	if err != nil {
		t.Fatal(err)
	}

	cleanup(t, a)

	if _, ok := a.UploadSession(t, s.ID); ok {
		t.Error("the session is still there")
	}
	if !exists(t, a, "media/uploads/2026/03/orphan.jpg") {
		t.Error("the file went while the backup held the lock")
	}
	release()
	if err := a.App.Removals.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exists(t, a, "media/uploads/2026/03/orphan.jpg") || exists(t, a, "chunks/"+s.ID) {
		t.Error("the deferred removals were not done")
	}
}

// TestCleanup_DatabaseErrorStops: a failing query ends the run with its
// error, at the walk or at a session's Write.
func TestCleanup_DatabaseErrorStops(t *testing.T) {
	t.Run("walk", func(t *testing.T) {
		a, _ := upApp(t)
		breakSessions(t, a)
		if _, err := a.App.Uploads.Cleanup(context.Background(), time.Hour); err == nil {
			t.Error("no error")
		}
	})
	t.Run("write", func(t *testing.T) {
		a, user := upApp(t)
		a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, CreatedAt: a.Clock().Now().Add(-48 * time.Hour)})
		execSQL(t, a, `ALTER TABLE kv RENAME TO kv_broken`)
		_, err := a.App.Uploads.Cleanup(context.Background(), time.Hour)
		if err == nil || !strings.Contains(err.Error(), "cleaning up an expired upload") {
			t.Errorf("err %v", err)
		}
	})
}

// TestCleanup_SessionCompletedSinceListedIsKept: the walk lists an expired
// incomplete session, and its completing chunk assembles it before the
// cleanup gets the lock. The delete re-checks expiry, so the now completed
// row and its fresh file are kept for the attach the form is about to make.
func TestCleanup_SessionCompletedSinceListedIsKept(t *testing.T) {
	a, user := upApp(t)
	a.App.Uploads.LockWait = 5 * time.Second
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: user.ID, TotalSize: 4, TotalChunks: 1,
		CreatedAt: a.Clock().Now().Add(-48 * time.Hour)})
	unlock, err := a.App.Uploads.Lock(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	done := make(chan media.CleanupReport, 1)
	go func() {
		r, err := a.App.Uploads.Cleanup(context.Background(), a.Config.Uploads.SessionTTL)
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	for a.App.Uploads.Waiting(s.ID) == 0 {
		time.Sleep(time.Millisecond)
	}
	if err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := store.CompleteUploadSession(tx.Context(), tx, s.ID, "image/jpeg", "uploads/2026/01/fresh.jpg", a.Clock().Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.App.Data.MkdirAll("media/uploads/2026/01", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := a.App.Data.WriteFile("media/uploads/2026/01/fresh.jpg", []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	unlock()

	if r := <-done; r != (media.CleanupReport{}) {
		t.Errorf("report %+v, want nothing done", r)
	}
	if _, ok := a.UploadSession(t, s.ID); !ok {
		t.Error("the session completed since the walk listed it was deleted")
	}
	if !exists(t, a, "media/uploads/2026/01/fresh.jpg") {
		t.Error("its assembled file was removed")
	}
}
