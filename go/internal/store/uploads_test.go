package store_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func uploadSession(t *testing.T, a *testkit.App, id string) (store.UploadSession, bool) {
	t.Helper()
	s, ok, err := store.UploadSessionByRouteKey(context.Background(), a.Store.Read(), id)
	if err != nil {
		t.Fatal(err)
	}
	return s, ok
}

// TestCreateUploadSession_PHPRow: init's row, with the column defaults
// UploadSession::create leaves (0, '[]', NULL path and completed_at).
func TestCreateUploadSession_PHPRow(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	id := "0190a1b2-0000-7000-8000-00000000abcd"
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		return store.CreateUploadSession(ctx, tx, store.NewUploadSession{
			ID: id, UserID: u.ID, OriginalFilename: "clip.mov", MimeType: "video/quicktime", TotalSize: 10, TotalChunks: 2,
		}, a.Clock().Now())
	})
	got, ok := uploadSession(t, a, id)
	now := store.NewText(store.FormatTime(a.Clock().Now()))
	want := store.UploadSession{ID: id, UserID: u.ID, OriginalFilename: "clip.mov", MimeType: "video/quicktime",
		TotalSize: 10, TotalChunks: 2, ReceivedChunks: 0, ReceivedChunkIndices: "[]", CreatedAt: now, UpdatedAt: now}
	if !ok || got != want {
		t.Fatalf("row %+v (found %v), want %+v", got, ok, want)
	}
	// A second insert of the same id is refused (the primary key).
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.CreateUploadSession(tx.Context(), tx, store.NewUploadSession{ID: id, UserID: u.ID}, a.Clock().Now())
	})
	if err == nil {
		t.Fatal("a duplicate id was inserted")
	}
}

func addChunk(t *testing.T, a *testkit.App, id string, index int64) (store.ChunkAdded, error) {
	t.Helper()
	var out store.ChunkAdded
	err := a.Store.Write(context.Background(), func(tx *store.Tx) (err error) {
		out, err = store.AddChunkIndex(tx.Context(), tx, id, index, a.Clock().Now())
		return err
	})
	return out, err
}

// TestAddChunkIndex_OnceAndMarker: a new index is appended and counted and
// bumps updated_at; a recorded one writes nothing; the index completing the
// set takes the assembling marker, once.
func TestAddChunkIndex_OnceAndMarker(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalChunks: 3})
	created := s.UpdatedAt

	a.Clock().Advance(time.Minute)
	got, err := addChunk(t, a, s.ID, 2)
	if err != nil || !got.Added || got.Assemble || got.Session.ReceivedChunks != 1 || got.Session.ReceivedChunkIndices != "[2]" {
		t.Fatalf("first chunk: %+v, %v", got, err)
	}
	row, _ := uploadSession(t, a, s.ID)
	if row != got.Session || row.UpdatedAt == created {
		t.Fatalf("stored %+v, returned %+v", row, got.Session)
	}

	a.Clock().Advance(time.Minute)
	again, err := addChunk(t, a, s.ID, 2)
	if err != nil || again.Added || again.Assemble || again.Session != row {
		t.Fatalf("repeated chunk: %+v, %v; want nothing written", again, err)
	}
	if after, _ := uploadSession(t, a, s.ID); after != row {
		t.Fatalf("a repeated index changed the row: %+v", after)
	}

	if got, err := addChunk(t, a, s.ID, 0); err != nil || got.Assemble || got.Session.ReceivedChunkIndices != "[2,0]" {
		t.Fatalf("second chunk: %+v, %v", got, err)
	}
	last, err := addChunk(t, a, s.ID, 1)
	if err != nil || !last.Added || !last.Assemble || last.Session.ReceivedChunks != 3 || last.Session.ReceivedChunkIndices != "[2,0,1]" {
		t.Fatalf("completing chunk: %+v, %v", last, err)
	}
	v, ok, err := store.GetKV(context.Background(), a.Store.Read(), store.UploadAssemblingKey(s.ID), a.Clock().Now())
	if err != nil || !ok || v != "1" {
		t.Fatalf("marker %q, %v, %v", v, ok, err)
	}
	// The set is complete, but the marker is taken: no second assembler.
	if got, err := addChunk(t, a, s.ID, 1); err != nil || got.Added || got.Assemble {
		t.Fatalf("chunk after completion: %+v, %v", got, err)
	}
	// Once the marker expires (an assembly that died), it can be taken again.
	a.Clock().Advance(11 * time.Minute)
	if got, err := addChunk(t, a, s.ID, 0); err != nil || !got.Assemble {
		t.Fatalf("chunk after the marker expired: %+v, %v", got, err)
	}
}

// TestAddChunkIndex_GoneRowIsErrNoRows: a cancel or attach deleted the row.
func TestAddChunkIndex_GoneRowIsErrNoRows(t *testing.T) {
	a := testkit.New(t)
	_, err := addChunk(t, a, "0190a1b2-0000-7000-8000-000000000999", 0)
	if !errors.Is(err, sql.ErrNoRows) || !errors.Is(err, store.ErrNoUploadSession) {
		t.Fatalf("err %v, want ErrNoUploadSession", err)
	}
	// Nothing else was written: no marker.
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM kv`); n != 0 {
		t.Fatalf("%d kv rows", n)
	}
}

// TestAddChunkIndex_LegacyStringIndices: rows from before D74 hold the
// index as the form sent it; PHP's intval reads each, and the next write
// stores integers. "+1" is index 1, so it is not recorded twice.
func TestAddChunkIndex_LegacyStringIndices(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalChunks: 3, RawIndices: `["0","+1"]`})
	if s.ReceivedChunks != 2 {
		t.Fatalf("fixture received %d", s.ReceivedChunks)
	}
	if got, err := addChunk(t, a, s.ID, 1); err != nil || got.Added {
		t.Fatalf("index 1 again: %+v, %v", got, err)
	}
	got, err := addChunk(t, a, s.ID, 2)
	if err != nil || !got.Added || !got.Assemble || got.Session.ReceivedChunkIndices != "[0,1,2]" {
		t.Fatalf("index 2: %+v, %v", got, err)
	}
}

// TestAddChunkIndex_DuplicatesCounted: count() counts what array_map gives,
// duplicates included, as PHP writes it.
func TestAddChunkIndex_DuplicatesCounted(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalChunks: 4, RawIndices: `["1"," 1"]`})
	got, err := addChunk(t, a, s.ID, 0)
	if err != nil || got.Session.ReceivedChunks != 3 || got.Session.ReceivedChunkIndices != "[1,1,0]" || got.Assemble {
		t.Fatalf("%+v, %v", got, err)
	}
}

// TestAddChunkIndex_BadListIsAnError: a stored value that is not a JSON
// list fails the write instead of being replaced.
func TestAddChunkIndex_BadListIsAnError(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, RawIndices: `[]`})
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE upload_sessions SET received_chunk_indices = '{"a":1}' WHERE id = ?`, s.ID)
		return err
	})
	if _, err := addChunk(t, a, s.ID, 0); err == nil {
		t.Fatal("no error")
	}
}

// TestChunkIndices_PHPIntval: each entry is PHP 8's (int) of what
// json_decode gives.
func TestChunkIndices_PHPIntval(t *testing.T) {
	for raw, want := range map[string][]int64{
		`[]`:                                {},
		`[0,1,2]`:                           {0, 1, 2},
		`["0","1"]`:                         {0, 1},
		`["+1"," 1","1 ","\n1","-0"]`:       {1, 1, 1, 1, 0},
		`["01","1.9","-1.9","1e3",".5"]`:    {1, 1, -1, 1000, 0},
		`["1.","1e","1e+","abc","","-"]`:    {1, 1, 1, 0, 0, 0},
		`["12abc","0x1A"," \t\u000b\f\r7"]`: {12, 0, 7},
		`[1.0, 2.9, -3.5, 1e2]`:             {1, 2, -3, 100},
		`[true,false,null]`:                 {1, 0, 0},
		`[[],[0],{},{"a":0}]`:               {0, 1, 0, 1},
		`["9999999999999999999"]`:           {9223372036854775807},
		`["-9999999999999999999"]`:          {-9223372036854775808},
		`["1e400", 1e400]`:                  {0, 0},
		`["1.e1","1.5e1",".5e1"]`:           {10, 15, 5},
	} {
		got, err := store.ChunkIndices(raw)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("ChunkIndices(%s) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{``, `{}`, `"0"`, `[`, `null`} {
		if got, err := store.ChunkIndices(raw); err == nil {
			t.Errorf("ChunkIndices(%q) = %v, want an error", raw, got)
		}
	}
}

// TestCompleteUploadSession_AndDelete: assembly's update, then the delete
// an attach or an unsupported upload runs; both report a gone row.
func TestCompleteUploadSession_AndDelete(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	s := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, TotalChunks: 1, Indices: []int64{0}})
	a.Clock().Advance(time.Hour)
	var ok bool
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		ok, err = store.CompleteUploadSession(ctx, tx, s.ID, "image/jpeg", "uploads/2026/01/x.jpg", a.Clock().Now())
		return err
	})
	got, _ := uploadSession(t, a, s.ID)
	now := store.NewText(store.FormatTime(a.Clock().Now()))
	if !ok || got.MimeType != "image/jpeg" || got.Path != store.NewText("uploads/2026/01/x.jpg") || got.CompletedAt != now ||
		got.UpdatedAt != now || got.CreatedAt == now {
		t.Fatalf("completed %+v (%v)", got, ok)
	}
	for _, want := range []bool{true, false} {
		appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
			ok, err = store.DeleteUploadSession(ctx, tx, s.ID)
			return err
		})
		if ok != want {
			t.Fatalf("delete reported %v, want %v", ok, want)
		}
	}
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		ok, err = store.CompleteUploadSession(ctx, tx, s.ID, "image/jpeg", "uploads/2026/01/x.jpg", a.Clock().Now())
		return err
	})
	if ok {
		t.Fatal("completing a gone row reported a row")
	}
}

// TestClaimUploadSessionForCancel_OnlyTheFirst: the claim deletes the row
// and returns its path; a second claim (the row already gone) gets none.
func TestClaimUploadSessionForCancel_OnlyTheFirst(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	done := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, Path: "uploads/2026/01/a.jpg", CompletedAt: a.Clock().Now()})
	open := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID})
	claim := func(id string) (store.Text, bool) {
		var p store.Text
		var ok bool
		appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
			p, ok, err = store.ClaimUploadSessionForCancel(ctx, tx, id)
			return err
		})
		return p, ok
	}
	if p, ok := claim(done.ID); !ok || p != store.NewText("uploads/2026/01/a.jpg") {
		t.Fatalf("claim of a completed session: %+v, %v", p, ok)
	}
	if p, ok := claim(done.ID); ok || p.Valid {
		t.Fatalf("second claim: %+v, %v", p, ok)
	}
	if p, ok := claim(open.ID); !ok || p.Valid {
		t.Fatalf("claim of an incomplete session: %+v, %v", p, ok)
	}
	if n := count(t, a.Store.Read(), `SELECT count(*) FROM upload_sessions`); n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

// TestExpiredUploads_BothKindsByID: the walk lists an incomplete session
// created before the TTL cut and a completed one completed before the
// 7-day cut, in id order across both kinds, in pages after the last id; a
// session at either cut is not expired (strictly before, as text).
func TestExpiredUploads_BothKindsByID(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	now := a.Clock().Now()
	e := store.UploadExpiry{IncompleteBefore: now.Add(-24 * time.Hour), CompletedBefore: now.Add(-7 * 24 * time.Hour)}
	mk := func(id string, created, completed time.Time) {
		a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, ID: id, CreatedAt: created, CompletedAt: completed})
	}
	old := now.Add(-30 * 24 * time.Hour)
	mk("0190a1b2-0000-7000-8000-000000000005", now.Add(-25*time.Hour), time.Time{}) // incomplete, expired
	mk("0190a1b2-0000-7000-8000-000000000001", old, now.Add(-8*24*time.Hour))       // completed, expired
	mk("0190a1b2-0000-7000-8000-000000000003", e.IncompleteBefore, time.Time{})     // at the cut: kept
	mk("0190a1b2-0000-7000-8000-000000000002", old, e.CompletedBefore)              // at the cut: kept
	mk("0190a1b2-0000-7000-8000-000000000004", old, now.Add(-6*24*time.Hour))       // completed recently: kept, though created long ago
	mk("0190a1b2-0000-7000-8000-000000000006", now.Add(-48*time.Hour), time.Time{}) // incomplete, expired
	mk("0190a1b2-0000-7000-8000-000000000007", now, time.Time{})                    // new: kept

	ids := func(after string, limit int) []string {
		rows, err := store.ExpiredUploads(context.Background(), a.Store.Read(), e, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	want := []string{"0190a1b2-0000-7000-8000-000000000001", "0190a1b2-0000-7000-8000-000000000005",
		"0190a1b2-0000-7000-8000-000000000006"}
	if got := ids("", 100); !slices.Equal(got, want) {
		t.Fatalf("expired %q, want %q", got, want)
	}
	if got := ids("", 2); !slices.Equal(got, want[:2]) {
		t.Fatalf("first page %q", got)
	}
	if got := ids(want[1], 2); !slices.Equal(got, want[2:]) {
		t.Fatalf("second page %q", got)
	}
}

// TestDeleteExpiredUpload_RechecksExpiry: the delete runs the walk's test
// again, so a session that is gone or no longer expired is left alone.
func TestDeleteExpiredUpload_RechecksExpiry(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	now := a.Clock().Now()
	e := store.UploadExpiry{IncompleteBefore: now.Add(-24 * time.Hour), CompletedBefore: now.Add(-7 * 24 * time.Hour)}
	old := now.Add(-30 * 24 * time.Hour)
	incomplete := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, CreatedAt: old})
	completed := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, CreatedAt: old, CompletedAt: old,
		Path: "uploads/2025/12/done.jpg"})
	// Listed as incomplete, then completed before the delete: kept.
	completedSince := a.CreateUploadSession(t, testkit.UploadOpts{UserID: u.ID, CreatedAt: old})
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := store.CompleteUploadSession(ctx, tx, completedSince.ID, "image/jpeg", "uploads/2026/01/new.jpg", now)
		return err
	})
	del := func(id string) (store.Text, bool) {
		var p store.Text
		var ok bool
		appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
			p, ok, err = store.DeleteExpiredUpload(ctx, tx, id, e)
			return err
		})
		return p, ok
	}
	if p, ok := del(incomplete.ID); !ok || p.Valid {
		t.Errorf("incomplete: %+v, %v", p, ok)
	}
	if p, ok := del(completed.ID); !ok || p != store.NewText("uploads/2025/12/done.jpg") {
		t.Errorf("completed: %+v, %v", p, ok)
	}
	if p, ok := del(completedSince.ID); ok || p.Valid {
		t.Errorf("completed since the walk: %+v, %v", p, ok)
	}
	if p, ok := del(incomplete.ID); ok || p.Valid {
		t.Errorf("gone: %+v, %v", p, ok)
	}
	if _, ok := uploadSession(t, a, completedSince.ID); !ok {
		t.Error("the session completed since the walk was deleted")
	}
}
