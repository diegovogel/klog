package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func mediaRow(t *testing.T, a *testkit.App, id int64) store.Media {
	t.Helper()
	m, ok, err := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("media %d: %v (found %v)", id, err, ok)
	}
	return m
}

// TestMediaByID_LiveOnly: Media::find skips a trashed row.
func TestMediaByID_LiveOnly(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	live := a.CreateMedia(t, store.MediableMemory, m.ID)
	trashed := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaTrashed())
	ctx := context.Background()
	if got, ok, err := store.MediaByID(ctx, a.Store.Read(), live.ID); err != nil || !ok || got != live {
		t.Errorf("live: %+v, %v, %v", got, ok, err)
	}
	for _, id := range []int64{trashed.ID, 9999} {
		if got, ok, err := store.MediaByID(ctx, a.Store.Read(), id); err != nil || ok {
			t.Errorf("media %d: %+v, %v, %v", id, got, ok, err)
		}
	}
}

// TestMediaByFilename_LowestLiveID: duplicates (two attaches of one upload
// before D9) give the lowest id, as PHP's unordered firstOrFail scans by
// rowid; trashed rows are skipped.
func TestMediaByFilename_LowestLiveID(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	const f = "11111111-1111-4111-8111-111111111111"
	trashed := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFilename(f), testkit.MediaTrashed())
	first := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFilename(f))
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFilename(f), testkit.MediaOrder(1))
	if trashed.ID > first.ID {
		t.Fatal("fixture order")
	}
	ctx := context.Background()
	if got, ok, err := store.MediaByFilename(ctx, a.Store.Read(), f); err != nil || !ok || got != first {
		t.Fatalf("got %+v, %v, %v; want media %d", got, ok, err, first.ID)
	}
	for _, name := range []string{"", "11111111", f + ".jpg", "11111111-1111-4111-8111-11111111111"} {
		if got, ok, err := store.MediaByFilename(ctx, a.Store.Read(), name); err != nil || ok {
			t.Errorf("%q: %+v, %v, %v", name, got, ok, err)
		}
	}
	// Only trashed rows: a miss.
	const g = "22222222-2222-4222-8222-222222222222"
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaFilename(g), testkit.MediaTrashed())
	if _, ok, err := store.MediaByFilename(ctx, a.Store.Read(), g); err != nil || ok {
		t.Errorf("trashed only: %v, %v", ok, err)
	}
}

// TestMediaPathInUse_IncludesTrashed: a soft-deleted row still uses its
// path (Q5); the match is the exact path.
func TestMediaPathInUse_IncludesTrashed(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaPath("uploads/2026/03/live.jpg"))
	a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaPath("uploads/2026/03/trashed.jpg"), testkit.MediaTrashed())
	for p, want := range map[string]bool{
		"uploads/2026/03/live.jpg": true, "uploads/2026/03/trashed.jpg": true,
		"uploads/2026/03/other.jpg": false, "uploads/2026/03/LIVE.jpg": false, "": false, "live.jpg": false,
	} {
		var got bool
		appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
			got, err = store.MediaPathInUse(ctx, tx, p)
			return err
		})
		if got != want {
			t.Errorf("MediaPathInUse(%q) = %v, want %v", p, got, want)
		}
		if got, err := store.MediaPathInUse(context.Background(), a.Store.Read(), p); err != nil || got != want {
			t.Errorf("MediaPathInUse(%q) on the read pool = %v, %v", p, got, err)
		}
	}
}

// TestSetMediaStatus_DirtyOnly: by id, trashed included; a status already
// set writes nothing (Eloquent saves only dirty attributes), and the live
// variant skips a trashed row.
func TestSetMediaStatus_DirtyOnly(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	live := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaHEIC())
	trashed := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaHEIC(), testkit.MediaTrashed())
	set := func(fn func(context.Context, *store.Tx, int64, store.ProcessingStatus, time.Time) (bool, error),
		id int64, s store.ProcessingStatus) bool {
		var ok bool
		appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
			ok, err = fn(ctx, tx, id, s, a.Clock().Now())
			return err
		})
		return ok
	}
	a.Clock().Advance(time.Minute)
	if !set(store.SetMediaStatus, live.ID, store.ProcessingProcessing) {
		t.Fatal("processing: no row changed")
	}
	got := mediaRow(t, a, live.ID)
	stamped := store.NewText(store.FormatTime(a.Clock().Now()))
	if got.ProcessingStatus != store.ProcessingProcessing || got.UpdatedAt != stamped {
		t.Fatalf("after processing: %+v", got)
	}
	a.Clock().Advance(time.Minute)
	if set(store.SetMediaStatus, live.ID, store.ProcessingProcessing) || mediaRow(t, a, live.ID) != got {
		t.Fatal("setting the same status wrote")
	}
	if !set(store.SetMediaStatus, trashed.ID, store.ProcessingComplete) ||
		mediaRow(t, a, trashed.ID).ProcessingStatus != store.ProcessingComplete {
		t.Fatal("a trashed row was not updated by id")
	}
	if set(store.SetLiveMediaStatus, trashed.ID, store.ProcessingFailed) ||
		mediaRow(t, a, trashed.ID).ProcessingStatus != store.ProcessingComplete {
		t.Fatal("the live variant updated a trashed row")
	}
	if !set(store.SetLiveMediaStatus, live.ID, store.ProcessingFailed) ||
		mediaRow(t, a, live.ID).ProcessingStatus != store.ProcessingFailed {
		t.Fatal("the live variant skipped a live row")
	}
	if set(store.SetLiveMediaStatus, live.ID, store.ProcessingFailed) {
		t.Fatal("failing a failed row wrote")
	}
	if set(store.SetMediaStatus, 9999, store.ProcessingComplete) {
		t.Fatal("a missing row changed")
	}
	for _, fn := range []func(context.Context, *store.Tx, int64, store.ProcessingStatus, time.Time) (bool, error){
		store.SetMediaStatus, store.SetLiveMediaStatus,
	} {
		err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			_, err := fn(tx.Context(), tx, live.ID, "done", a.Clock().Now())
			return err
		})
		if err == nil {
			t.Error("an unknown status was written")
		}
	}
}

// TestFinishConversion_ByIDTrashedIncluded: the conversions' updates set
// path, type, size and complete by id, trashed rows too (both rows here
// are trashed); the image keeps its metadata, the video stores the given
// JSON; a missing row reports false.
func TestFinishConversion_ByIDTrashedIncluded(t *testing.T) {
	a := testkit.New(t)
	m := a.CreateMemory(t)
	img := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaHEIC(), testkit.MediaProcessing(), testkit.MediaTrashed())
	vid := a.CreateMedia(t, store.MediableMemory, m.ID, testkit.MediaMOV(), testkit.MediaProcessing(), testkit.MediaTrashed())
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE media SET metadata = '{"kept":true}' WHERE id = ?`, img.ID)
		return err
	})
	a.Clock().Advance(time.Hour)
	now := a.Clock().Now()
	stamp := store.NewText(store.FormatTime(now))
	var okImg, okVid, okGone bool
	appWrite(t, a, func(ctx context.Context, tx *store.Tx) (err error) {
		if okImg, err = store.FinishImageConversion(ctx, tx, img.ID, "uploads/2026/01/i.jpg", 321, now); err != nil {
			return err
		}
		if okVid, err = store.FinishVideoConversion(ctx, tx, vid.ID, "uploads/2026/01/v.mp4", 654,
			`{"width":1920,"height":1080,"duration":12.5}`, now); err != nil {
			return err
		}
		okGone, err = store.FinishImageConversion(ctx, tx, 9999, "x.jpg", 1, now)
		return err
	})
	if !okImg || !okVid || okGone {
		t.Fatalf("reported %v %v %v", okImg, okVid, okGone)
	}
	gi, gv := mediaRow(t, a, img.ID), mediaRow(t, a, vid.ID)
	wantImg := img
	wantImg.Path, wantImg.MimeType, wantImg.Size, wantImg.ProcessingStatus = "uploads/2026/01/i.jpg", "image/jpeg", 321, store.ProcessingComplete
	wantImg.UpdatedAt, wantImg.Metadata = stamp, store.NewText(`{"kept":true}`)
	if gi != wantImg {
		t.Errorf("image %+v\nwant %+v", gi, wantImg)
	}
	wantVid := vid
	wantVid.Path, wantVid.MimeType, wantVid.Size, wantVid.ProcessingStatus = "uploads/2026/01/v.mp4", "video/mp4", 654, store.ProcessingComplete
	wantVid.UpdatedAt, wantVid.Metadata = stamp, store.NewText(`{"width":1920,"height":1080,"duration":12.5}`)
	if gv != wantVid {
		t.Errorf("video %+v\nwant %+v", gv, wantVid)
	}
}
