package media_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// Ports of tests/Feature/OptimizeMediaJobTest.php's "OptimizeMedia job"
// (the dispatch half is memories'), and Go tests of the optimize_media job
// (architecture 8.1, 9.5): the Optimizer over a fake converter, as the PHP
// tests mock MediaOptimizationService.

// optConv is a fake converter: it records its calls and, unless a test
// replaces a conversion, writes a small output 0644 (the Optimizer makes
// it 0600) and returns a 64x48 result.
type optConv struct {
	a     *testkit.App
	image func(ctx context.Context, in, out string) (media.ImageResult, error)
	video func(ctx context.Context, in, out, mime string) (media.VideoResult, error)
	mu    sync.Mutex
	calls []string
}

var (
	convertedJPEG = []byte("\xff\xd8\xff\xe0converted jpeg")
	convertedMP4  = []byte("\x00\x00\x00\x18ftypisomconverted mp4")
)

func (c *optConv) record(call string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, call)
}

func (c *optConv) Calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *optConv) Image(ctx context.Context, in, out string) (media.ImageResult, error) {
	c.record("image " + in)
	if c.image != nil {
		return c.image(ctx, in, out)
	}
	if err := c.a.Data.WriteFile(out, convertedJPEG, 0o644); err != nil {
		return media.ImageResult{}, err
	}
	return media.ImageResult{Width: 64, Height: 48, Size: int64(len(convertedJPEG))}, nil
}

func (c *optConv) Video(ctx context.Context, in, out, mime string) (media.VideoResult, error) {
	c.record("video " + in + " " + mime)
	if c.video != nil {
		return c.video(ctx, in, out, mime)
	}
	if err := c.a.Data.WriteFile(out, convertedMP4, 0o644); err != nil {
		return media.VideoResult{}, err
	}
	d := 1.5
	return media.VideoResult{Width: 64, Height: 48, Duration: &d}, nil
}

// optApp is an app and its optimize_media job over a fake converter.
func optApp(t *testing.T) (*testkit.App, *media.Optimizer, *optConv) {
	t.Helper()
	a := testkit.New(t)
	conv := &optConv{a: a}
	return a, a.Optimizer(conv), conv
}

// optMedia is a media row of a new memory, with its original on disk
// unless the options say otherwise (Media::factory()->...->create()).
func optMedia(t *testing.T, a *testkit.App, opts ...testkit.MediaOption) store.Media {
	t.Helper()
	m := a.CreateMemory(t)
	return a.CreateMedia(t, store.MediableMemory, m.ID, append([]testkit.MediaOption{testkit.MediaFile([]byte("original bytes"))}, opts...)...)
}

// payload is the job's payload for a media row.
func payload(id int64) string { return fmt.Sprintf(`{"media_id":%d}`, id) }

// optRun runs one attempt of job 1 for the row.
func optRun(o *media.Optimizer, id int64) error {
	return o.Run(context.Background(), 1, payload(id))
}

// mediaRow reads a media row, trashed or not.
func mediaRow(t *testing.T, a *testkit.App, id int64) (store.Media, bool) {
	t.Helper()
	m, ok, err := store.MediaByIDWithTrashed(context.Background(), a.Store.Read(), id)
	if err != nil {
		t.Fatal(err)
	}
	return m, ok
}

// mediaFile reports whether a file is at rel under data/media, and its
// mode.
func mediaFile(a *testkit.App, rel string) (fs.FileMode, bool) {
	fi, err := a.App.Media.Lstat(rel)
	if err != nil {
		return 0, false
	}
	return fi.Mode(), true
}

// exec runs a statement against the app's database.
func exec(t *testing.T, a *testkit.App, query string, args ...any) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query, args...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// records are the app's log records with this message.
func records(t *testing.T, a *testkit.App, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.SplitSeq(a.Logs(), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(line), &r) == nil && r["msg"] == msg {
			out = append(out, r)
		}
	}
	return out
}

func TestOptimizeMediaJob_OptimizeMediaJob_SkipsProcessingWhenMediaDoesNotExist(t *testing.T) {
	a, o, conv := optApp(t)
	if err := optRun(o, 999999); err != nil {
		t.Fatal(err)
	}
	if _, ok := mediaRow(t, a, 999999); ok || len(conv.Calls()) != 0 {
		t.Errorf("row %v, calls %q", ok, conv.Calls())
	}
}

func TestOptimizeMediaJob_OptimizeMediaJob_SkipsProcessingWhenMediaIsAlreadyComplete(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaImage(), testkit.MediaStatus(store.ProcessingComplete))
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingComplete || got.UpdatedAt != m.UpdatedAt || len(conv.Calls()) != 0 {
		t.Errorf("row %+v, calls %q", got, conv.Calls())
	}
}

func TestOptimizeMediaJob_OptimizeMediaJob_RethrowsExceptionsToAllowQueueRetries(t *testing.T) {
	a, o, conv := optApp(t)
	conv.image = func(context.Context, string, string) (media.ImageResult, error) {
		return media.ImageResult{}, errors.New("Imagick not available")
	}
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaStatus(store.ProcessingPending))
	if err := optRun(o, m.ID); err == nil || err.Error() != "Imagick not available" {
		t.Fatalf("err = %v", err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingProcessing {
		t.Errorf("status %s, want processing", got.ProcessingStatus)
	}
	recs := records(t, a, fmt.Sprintf("Media optimization failed for Media #%d", m.ID))
	if len(recs) != 1 || recs[0]["level"] != "WARN" || recs[0]["error"] != "Imagick not available" ||
		recs[0]["path"] != m.Path || recs[0]["mime_type"] != "image/heic" {
		t.Errorf("log %v", recs)
	}
}

// The worker's report is the attempt's one mail, and it names no file: both
// attempts of both files are one message (D140).
func TestOptimizeMediaJob_OptimizeMediaJob_ReportsAFailedAttemptOnceWithAMessageThatNamesNoFile(t *testing.T) {
	a := testkit.New(t)
	a.RegisterMediaJobs(&optConv{a: a, image: func(_ context.Context, in, _ string) (media.ImageResult, error) {
		return media.ImageResult{}, fmt.Errorf("heif-dec: %w", &fs.PathError{Op: "decode", Path: in, Err: errors.New("no decode delegate")})
	}})
	w := a.Worker()
	var files []store.Media
	for range 2 {
		m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaStatus(store.ProcessingPending))
		files = append(files, m)
		enqueue(t, a, m.ID)
	}
	for range 4 {
		if ran, err := w.RunOnce(context.Background()); !ran || err != nil {
			t.Fatal(ran, err)
		}
	}

	const sentence = "A photo or video could not be converted; the server log says which file and why."
	mails := a.ErrorMails(t)
	if len(mails) != 1 || !strings.HasSuffix(mails[0].Subject, "Error: "+sentence) {
		t.Fatalf("%d error mails: %v", len(mails), mails)
	}
	for _, leak := range []string{"decode delegate", "heif-dec", files[0].Filename, files[1].Filename} {
		if strings.Contains(mails[0].HTML, leak) {
			t.Errorf("the mail holds %q", leak)
		}
	}
	// The log says which file and why, below the level that is mailed, and
	// so does the job.
	for _, m := range files {
		recs := records(t, a, fmt.Sprintf("Media optimization failed for Media #%d", m.ID))
		if len(recs) != 2 {
			t.Fatalf("%d lines for Media #%d, want 2", len(recs), m.ID)
		}
		cause, _ := recs[0]["error"].(string)
		if recs[0]["level"] != "WARN" || recs[0]["path"] != m.Path || !strings.Contains(cause, "no decode delegate") {
			t.Errorf("log %v", recs[0])
		}
	}
	// The reported record names it too, for a server that logs errors only.
	var reported []any
	for _, r := range records(t, a, "heif-dec: decode media/"+files[0].Path+": no decode delegate") {
		if r["level"] == "ERROR" && r["path"] == files[0].Path {
			reported = append(reported, r["media_id"])
		}
	}
	if len(reported) != 2 || reported[0] != float64(files[0].ID) {
		t.Errorf("reported media ids %v", reported)
	}
	for _, last := range queryLastErrors(t, a) {
		if !strings.Contains(last, "no decode delegate") {
			t.Errorf("last_error %q", last)
		}
	}
}

func queryLastErrors(t *testing.T, a *testkit.App) []string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), `SELECT last_error FROM jobs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		t.Fatalf("%d jobs: %v", len(out), err)
	}
	return out
}

func TestOptimizeMediaJob_OptimizeMediaJob_SetsStatusToFailedViaFailedAfterAllRetriesExhausted(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaStatus(store.ProcessingProcessing))
	failed(t, a, o, m.ID)
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingFailed {
		t.Errorf("status %s, want failed", got.ProcessingStatus)
	}
}

// failed runs the job's failure hook in a Write, as the worker does.
func failed(t *testing.T, a *testkit.App, o *media.Optimizer, id int64) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return o.Failed(tx.Context(), tx, payload(id))
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOptimizeMediaJob_OptimizeMediaJob_TransitionsFromPendingToProcessingBeforeConversion(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaStatus(store.ProcessingPending))
	var seen []store.ProcessingStatus
	conv.image = func(ctx context.Context, in, out string) (media.ImageResult, error) {
		got, _ := mediaRow(t, a, m.ID)
		seen = append(seen, got.ProcessingStatus)
		if store.InWrite(ctx) {
			t.Error("the conversion runs inside a Write")
		}
		if err := a.Data.WriteFile(out, convertedJPEG, 0o600); err != nil {
			return media.ImageResult{}, err
		}
		return media.ImageResult{Size: int64(len(convertedJPEG))}, nil
	}
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != store.ProcessingProcessing {
		t.Errorf("statuses during the conversion %q", seen)
	}
}

// The image is converted beside the original as <filename>.jpg: the
// filename and the metadata column stay, the row records the JPEG, the
// file is 0600, and the original is gone.
func TestOptimize_FilenameUnchangedAndImageMetadataKept(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaFilename("0190a1b2-0000-7000-8000-000000000001"),
		testkit.MediaPath("uploads/2026/03/0190a1b2-0000-7000-8000-000000000001.heic"))
	exec(t, a, `UPDATE media SET metadata = '{"width":4032,"height":3024}' WHERE id = ?`, m.ID)
	a.Clock().Advance(5 * 60e9)
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := mediaRow(t, a, m.ID)
	want := "uploads/2026/03/0190a1b2-0000-7000-8000-000000000001.jpg"
	if got.Path != want || got.Filename != m.Filename || got.MimeType != "image/jpeg" || got.Size != int64(len(convertedJPEG)) ||
		got.ProcessingStatus != store.ProcessingComplete || got.Metadata.V != `{"width":4032,"height":3024}` ||
		got.Type != store.MediaImage || got.UpdatedAt.V != store.FormatTime(a.Clock().Now()) {
		t.Errorf("row %+v", got)
	}
	if mode, ok := mediaFile(a, want); !ok || mode.Perm() != 0o600 {
		t.Errorf("converted file %v %v", mode, ok)
	}
	if _, ok := mediaFile(a, m.Path); ok {
		t.Error("the original is still there")
	}
	if c := conv.Calls(); len(c) != 1 || c[0] != "image media/"+m.Path {
		t.Errorf("calls %q", c)
	}
	if entries, err := fs.ReadDir(a.Data.FS(), a.Tmp+"/convert"); err != nil || len(entries) != 0 {
		t.Errorf("work folders left: %v %v", entries, err)
	}
}

// The video gets path, type and size of the MP4 and the metadata PHP's
// array cast writes, whole numbers with no fraction and no length as null.
func TestOptimize_VideoRecordsPHPMetadata(t *testing.T) {
	for name, c := range map[string]struct {
		duration *float64
		want     string
	}{
		"fraction":     {ptr(1.5), `{"width":64,"height":48,"duration":1.5}`},
		"whole number": {ptr(12), `{"width":64,"height":48,"duration":12}`},
		"tiny":         {ptr(0.00001), `{"width":64,"height":48,"duration":1.0e-5}`},
		"huge":         {ptr(1e17), `{"width":64,"height":48,"duration":1.0e+17}`},
		"long digits":  {ptr(123456789012345678), `{"width":64,"height":48,"duration":1.2345678901234568e+17}`},
		"last plain":   {ptr(1e16), `{"width":64,"height":48,"duration":10000000000000000}`},
		"no length":    {nil, `{"width":64,"height":48,"duration":null}`},
	} {
		t.Run(name, func(t *testing.T) {
			a, o, conv := optApp(t)
			conv.video = func(_ context.Context, _, out, _ string) (media.VideoResult, error) {
				if err := a.Data.WriteFile(out, convertedMP4, 0o600); err != nil {
					return media.VideoResult{}, err
				}
				return media.VideoResult{Width: 64, Height: 48, Duration: c.duration}, nil
			}
			m := optMedia(t, a, testkit.MediaMOV())
			if err := optRun(o, m.ID); err != nil {
				t.Fatal(err)
			}
			got, _ := mediaRow(t, a, m.ID)
			if got.Path != strings.TrimSuffix(m.Path, ".mov")+".mp4" || got.MimeType != "video/mp4" || got.Type != store.MediaVideo ||
				got.Size != int64(len(convertedMP4)) || got.Metadata.V != c.want || got.ProcessingStatus != store.ProcessingComplete {
				t.Errorf("row %+v", got)
			}
			if cl := conv.Calls(); len(cl) != 1 || cl[0] != "video media/"+m.Path+" video/quicktime" {
				t.Errorf("calls %q", cl)
			}
		})
	}
}

func ptr(f float64) *float64 { return &f }

// A type that needs no conversion is marked complete without one.
func TestOptimize_NothingToConvertIsComplete(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaImage(), testkit.MediaStatus(store.ProcessingPending))
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingComplete || got.Path != m.Path || len(conv.Calls()) != 0 {
		t.Errorf("row %+v, calls %q", got, conv.Calls())
	}
}

// The original is removed after the commit, through the removals: while a
// backup holds the removals lock the job still finishes, the row already
// names the JPEG, and the original goes once the lock is free.
func TestOptimize_OriginalRemovedAfterCommit(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, false)
	if err != nil || !ok {
		t.Fatalf("backup lock: %v %v", ok, err)
	}
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := mediaRow(t, a, m.ID)
	if _, ok := mediaFile(a, m.Path); !ok || got.MimeType != "image/jpeg" {
		t.Errorf("original kept %v, row %+v", ok, got)
	}
	if p := a.Removals.Pending(); len(p) != 1 || p[0] != "media/"+m.Path {
		t.Errorf("pending %q", p)
	}
	release()
	if err := a.Removals.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := mediaFile(a, m.Path); ok {
		t.Error("the original is still there")
	}
}

// When the Write that records the conversion fails, the row is as it was,
// the original stays and the converted file is removed.
func TestOptimize_FailedRecordKeepsTheOriginal(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	exec(t, a, `CREATE TRIGGER optimize_fails BEFORE UPDATE OF path ON media BEGIN SELECT RAISE(ABORT, 'recording fails'); END`)
	err := optRun(o, m.ID)
	if err == nil || !strings.Contains(err.Error(), "recording fails") {
		t.Fatalf("err = %v", err)
	}
	exec(t, a, `DROP TRIGGER optimize_fails`)
	got, _ := mediaRow(t, a, m.ID)
	if got.Path != m.Path || got.MimeType != "image/heic" || got.ProcessingStatus != store.ProcessingProcessing {
		t.Errorf("row %+v", got)
	}
	if _, ok := mediaFile(a, m.Path); !ok {
		t.Error("the original was removed")
	}
	if _, ok := mediaFile(a, strings.TrimSuffix(m.Path, ".heic")+".jpg"); ok {
		t.Error("the converted file was kept")
	}
}

// A conversion whose recording failed while a backup held the removals
// lock does not take the retry's file with it: the converted file's name
// is the same on every attempt, so a removal still queued for it must be
// dropped before the retry puts its own file there.
func TestOptimize_RetryKeepsItsFileWhenAnEarlierRemovalWaits(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	newPath := strings.TrimSuffix(m.Path, ".heic") + ".jpg"
	release, ok, err := config.TryFlock(a.Data, config.FileRemovalsLock, false)
	if err != nil || !ok {
		t.Fatalf("the backup's lock: ok %v, %v", ok, err)
	}
	defer release()
	exec(t, a, `CREATE TRIGGER optimize_fails BEFORE UPDATE OF path ON media BEGIN SELECT RAISE(ABORT, 'recording fails'); END`)
	if err := optRun(o, m.ID); err == nil {
		t.Fatal("the first attempt did not fail")
	}
	exec(t, a, `DROP TRIGGER optimize_fails`)
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	release()
	if err := a.Removals.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.Path != newPath || got.ProcessingStatus != store.ProcessingComplete {
		t.Errorf("row %+v", got)
	}
	if _, ok := mediaFile(a, newPath); !ok {
		t.Error("the file the row names is gone")
	}
	if _, ok := mediaFile(a, m.Path); ok {
		t.Error("the original is still there")
	}
}

// With no ffmpeg on the server, a conversion fails on its first attempt,
// with no second one, and the row is marked failed.
func TestOptimize_MissingFFmpegFailsAtOnce(t *testing.T) {
	for _, kind := range []testkit.MediaOption{testkit.MediaHEIC(), testkit.MediaMOV()} {
		a := testkit.New(t)
		a.StartMediaOn(t, "")
		m := optMedia(t, a, kind)
		enqueue(t, a, m.ID)
		if n := a.DrainJobs(t); n != 1 {
			t.Errorf("%d attempts, want 1", n)
		}
		j := soleJob(t, a)
		if j.State != store.JobFailed || j.LastError.V != "ffmpeg is not installed" {
			t.Errorf("job %+v", j)
		}
		if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingFailed {
			t.Errorf("%s: status %s", m.MimeType, got.ProcessingStatus)
		}
	}
}

// A failed attempt leaves the row processing while attempts remain; the
// last one marks it failed. Each attempt logs PHP's line.
func TestOptimize_FailedStaysProcessingUntilLastAttempt(t *testing.T) {
	a := testkit.New(t)
	conv := &optConv{a: a, video: func(context.Context, string, string, string) (media.VideoResult, error) {
		return media.VideoResult{}, errors.New("ffmpeg failed with exit code 1: moov atom not found")
	}}
	a.RegisterMediaJobs(conv)
	m := optMedia(t, a, testkit.MediaMOV())
	enqueue(t, a, m.ID)
	w := a.Worker()
	if ran, err := w.RunOnce(context.Background()); !ran || err != nil {
		t.Fatal(ran, err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingProcessing || soleJob(t, a).State != store.JobQueued {
		t.Errorf("after the first attempt: status %s, job %s", got.ProcessingStatus, soleJob(t, a).State)
	}
	if ran, err := w.RunOnce(context.Background()); !ran || err != nil {
		t.Fatal(ran, err)
	}
	j := soleJob(t, a)
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingFailed || j.State != store.JobFailed ||
		j.LastError.V != "ffmpeg failed with exit code 1: moov atom not found" {
		t.Errorf("after the last attempt: status %s, job %+v", got.ProcessingStatus, j)
	}
	if n := len(records(t, a, fmt.Sprintf("Media optimization failed for Media #%d", m.ID))); n != 2 {
		t.Errorf("%d failure lines, want 2", n)
	}
}

// A row trashed while it converted is still updated (PHP's save() is by
// id), so a restore shows the converted file.
func TestOptimize_SoftDeletedDuringConversionStillUpdated(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	conv.image = func(ctx context.Context, in, out string) (media.ImageResult, error) {
		exec(t, a, `UPDATE media SET deleted_at = ? WHERE id = ?`, store.FormatTime(a.Clock().Now()), m.ID)
		return (&optConv{a: a}).Image(ctx, in, out)
	}
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := mediaRow(t, a, m.ID)
	newPath := strings.TrimSuffix(m.Path, ".heic") + ".jpg"
	if !got.DeletedAt.Valid || got.Path != newPath || got.MimeType != "image/jpeg" || got.ProcessingStatus != store.ProcessingComplete {
		t.Errorf("row %+v", got)
	}
	if _, ok := mediaFile(a, newPath); !ok {
		t.Error("the converted file is missing")
	}
	if _, ok := mediaFile(a, m.Path); ok {
		t.Error("the original is still there")
	}
}

// A row deleted for good while it converted leaves no converted file that
// no row names; the job ends done.
func TestOptimize_ForceDeletedDuringConversionRemovesOutput(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	conv.image = func(ctx context.Context, in, out string) (media.ImageResult, error) {
		exec(t, a, `DELETE FROM media WHERE id = ?`, m.ID)
		return (&optConv{a: a}).Image(ctx, in, out)
	}
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := mediaFile(a, strings.TrimSuffix(m.Path, ".heic")+".jpg"); ok {
		t.Error("the converted file was kept")
	}
	if n := len(records(t, a, fmt.Sprintf("Media #%d was deleted while it converted; the converted file is not kept", m.ID))); n != 1 {
		t.Errorf("%d info lines", n)
	}
}

// A converted file another row names (pre-D9 duplicate filenames) is kept
// when its own row is gone.
func TestOptimize_ForceDeletedKeepsAFileAnotherRowNames(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	newPath := strings.TrimSuffix(m.Path, ".heic") + ".jpg"
	other := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, other.ID, testkit.MediaPath(newPath))
	conv.image = func(ctx context.Context, in, out string) (media.ImageResult, error) {
		exec(t, a, `DELETE FROM media WHERE id = ?`, m.ID)
		return (&optConv{a: a}).Image(ctx, in, out)
	}
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := mediaFile(a, newPath); !ok {
		t.Error("the file another row names was removed")
	}
}

// OptimizeMedia::failed updates what Media::find returns: a trashed row
// keeps its status.
func TestOptimize_FailedHookSkipsTrashedRow(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaStatus(store.ProcessingProcessing), testkit.MediaTrashed())
	failed(t, a, o, m.ID)
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingProcessing {
		t.Errorf("status %s, want processing", got.ProcessingStatus)
	}
	// And a payload that names no row is no failure of the hook.
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error { return o.Failed(tx.Context(), tx, `{}`) })
	if err != nil {
		t.Error(err)
	}
}

// Whatever mode the converter leaves, the stored file is 0600
// (architecture 9.2).
func TestOptimize_OutputIs0600(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaMOV())
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if mode, ok := mediaFile(a, strings.TrimSuffix(m.Path, ".mov")+".mp4"); !ok || mode != 0o600 {
		t.Errorf("mode %v %v", mode, ok)
	}
}

// A video whose audio tracks FFmpeg cannot decode logs PHP's warning with
// their codecs, whether or not the conversion then succeeds.
func TestOptimize_NoDecodableAudioWarns(t *testing.T) {
	for _, fail := range []bool{false, true} {
		a, o, conv := optApp(t)
		conv.video = func(_ context.Context, _, out, _ string) (media.VideoResult, error) {
			res := media.VideoResult{Width: 64, Height: 48, UndecodableAudio: []string{"apac", "apac"}}
			if fail {
				return res, errors.New("ffmpeg failed")
			}
			return res, a.Data.WriteFile(out, convertedMP4, 0o600)
		}
		m := optMedia(t, a, testkit.MediaMOV())
		if err := optRun(o, m.ID); (err != nil) != fail {
			t.Fatalf("err = %v", err)
		}
		recs := records(t, a, fmt.Sprintf("Video for Media #%d has no decodable audio track; converted without sound", m.ID))
		if len(recs) != 1 || recs[0]["level"] != "WARN" || fmt.Sprint(recs[0]["codecs"]) != "[apac apac]" {
			t.Errorf("fail %v: log %v", fail, recs)
		}
	}
}

// A filename that is not a plain name never reaches a program or a path.
func TestOptimize_RefusesAFilenameThatIsNotAPlainName(t *testing.T) {
	for _, name := range []string{"../escape", "a/b", ".hidden", "", "naïve", strings.Repeat("a", 201)} {
		a, o, conv := optApp(t)
		m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaPath("uploads/2026/03/x.heic"))
		exec(t, a, `UPDATE media SET filename = ? WHERE id = ?`, name, m.ID)
		if err := optRun(o, m.ID); !errors.Is(err, media.ErrUnconvertible) || !strings.Contains(err.Error(), "cannot name a converted file") {
			t.Errorf("%q: err = %v", name, err)
		}
		if len(conv.Calls()) != 0 {
			t.Errorf("%q: calls %q", name, conv.Calls())
		}
	}
}

// A conversion the worker's shutdown stops is queued again with no failure
// logged (the attempt is refunded); one the job's deadline stops is a
// failure and logs PHP's line.
func TestOptimize_ShutdownIsNoFailure(t *testing.T) {
	a := testkit.New(t)
	started := make(chan struct{})
	a.RegisterMediaJobs(&optConv{a: a, image: func(ctx context.Context, _, _ string) (media.ImageResult, error) {
		close(started)
		<-ctx.Done()
		return media.ImageResult{}, fmt.Errorf("heif-dec: %w", ctx.Err())
	}})
	m := optMedia(t, a, testkit.MediaHEIC())
	enqueue(t, a, m.ID)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Worker().Run(ctx); close(done) }()
	<-started
	cancel()
	<-done
	if recs := records(t, a, fmt.Sprintf("Media optimization failed for Media #%d", m.ID)); len(recs) != 0 {
		t.Errorf("the shutdown logged a failure: %v", recs)
	}
	if j := soleJob(t, a); j.State != store.JobQueued || j.Attempts != 0 {
		t.Errorf("job %+v", j)
	}

	b, o, conv := optApp(t)
	conv.image = func(ctx context.Context, _, _ string) (media.ImageResult, error) {
		<-ctx.Done()
		return media.ImageResult{}, fmt.Errorf("heif-dec: %w", ctx.Err())
	}
	m = optMedia(t, b, testkit.MediaHEIC())
	// Long enough for the row to be read first, also under the race
	// detector: the deadline is to end the conversion.
	tctx, tcancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer tcancel()
	if err := o.Run(tctx, 1, payload(m.ID)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if recs := records(t, b, fmt.Sprintf("Media optimization failed for Media #%d", m.ID)); len(recs) != 1 {
		t.Errorf("a timed-out conversion logged %d failure lines, want 1", len(recs))
	}
}

// A row that failed before is converted again (PHP skips only complete).
func TestOptimize_FailedRowIsConvertedAgain(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaFailed())
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingComplete || got.MimeType != "image/jpeg" || len(conv.Calls()) != 1 {
		t.Errorf("row %+v, calls %q", got, conv.Calls())
	}
}

// A stop that comes as the conversion ends does not lose it: the Write
// that records it ignores the job's cancellation.
func TestOptimize_RecordingIgnoresTheJobsCancellation(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conv.image = func(ctx context.Context, in, out string) (media.ImageResult, error) {
		cancel()
		return (&optConv{a: a}).Image(ctx, in, out)
	}
	if err := o.Run(ctx, 1, payload(m.ID)); err != nil {
		t.Fatal(err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.ProcessingStatus != store.ProcessingComplete || got.MimeType != "image/jpeg" {
		t.Errorf("row %+v", got)
	}
	if _, ok := mediaFile(a, m.Path); ok {
		t.Error("the original is still there")
	}
}

// What the converter leaves must be a regular file: a folder (or a link)
// is never moved into media/ or recorded.
func TestOptimize_ConvertedFileMustBeRegular(t *testing.T) {
	a, o, conv := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	conv.image = func(_ context.Context, _, out string) (media.ImageResult, error) {
		return media.ImageResult{}, a.Data.Mkdir(out, 0o700)
	}
	if err := optRun(o, m.ID); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v", err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.Path != m.Path || got.MimeType != "image/heic" {
		t.Errorf("row %+v", got)
	}
	if _, ok := mediaFile(a, m.Path); !ok {
		t.Error("the original was removed")
	}
	if _, ok := mediaFile(a, strings.TrimSuffix(m.Path, ".heic")+".jpg"); ok {
		t.Error("something was placed as the converted file")
	}
}

// The converted file's bytes and its new name are synced before the
// original goes; a failed sync keeps the original and the row as they
// were.
func TestOptimize_SyncsTheFileAndItsFolder(t *testing.T) {
	var files, folders []string
	restoreFile := media.SetSyncFile(func(_ *os.Root, name string) error {
		files = append(files, name)
		return nil
	})
	restoreFolder := media.SetSyncFolder(func(_ *os.Root, name string) error {
		folders = append(folders, name)
		return nil
	})
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	err := optRun(o, m.ID)
	restoreFile()
	restoreFolder()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != a.Tmp+"/convert/1/out.jpg" {
		t.Errorf("synced files %q", files)
	}
	if want := "media/" + path.Dir(m.Path); len(folders) != 1 || folders[0] != want {
		t.Errorf("synced folders %q, want %q", folders, want)
	}

	for name, set := range map[string]func(func(*os.Root, string) error) func(){
		"file": media.SetSyncFile, "folder": media.SetSyncFolder,
	} {
		t.Run(name, func(t *testing.T) {
			restore := set(func(*os.Root, string) error { return errors.New("sync failed") })
			defer restore()
			a, o, _ := optApp(t)
			m := optMedia(t, a, testkit.MediaHEIC())
			if err := optRun(o, m.ID); err == nil || !strings.Contains(err.Error(), "sync failed") {
				t.Fatalf("err = %v", err)
			}
			if got, _ := mediaRow(t, a, m.ID); got.Path != m.Path || got.MimeType != "image/heic" {
				t.Errorf("row %+v", got)
			}
			if _, ok := mediaFile(a, m.Path); !ok {
				t.Error("the original was removed")
			}
			if _, ok := mediaFile(a, strings.TrimSuffix(m.Path, ".heic")+".jpg"); ok {
				t.Error("the converted file was kept")
			}
		})
	}
}

// A row whose path already is <filename>.jpg (a HEIC stored under that
// name) is converted in place: the converted file replaces the original
// and is not then removed as the original.
func TestOptimize_ConvertedOverTheOriginalIsKept(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC(), testkit.MediaFilename("abc"), testkit.MediaPath("uploads/2026/03/abc.jpg"))
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := mediaRow(t, a, m.ID)
	b, err := a.App.Media.ReadFile(m.Path)
	if got.Path != m.Path || got.MimeType != "image/jpeg" || err != nil || string(b) != string(convertedJPEG) {
		t.Errorf("row %+v, file %q %v", got, b, err)
	}
	if p := a.Removals.Pending(); len(p) != 0 {
		t.Errorf("pending removals %q", p)
	}
}

// An original another row names (a pre-D9 duplicate, here trashed) is not
// removed after the conversion.
func TestOptimize_KeepsAnOriginalAnotherRowNames(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	other := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, other.ID, testkit.MediaHEIC(), testkit.MediaPath(m.Path), testkit.MediaTrashed())
	if err := optRun(o, m.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := mediaRow(t, a, m.ID); got.MimeType != "image/jpeg" {
		t.Errorf("row %+v", got)
	}
	if _, ok := mediaFile(a, m.Path); !ok {
		t.Error("the original another row names was removed")
	}
}

// When recording fails, a converted file another row names is kept.
func TestOptimize_FailedRecordKeepsAFileAnotherRowNames(t *testing.T) {
	a, o, _ := optApp(t)
	m := optMedia(t, a, testkit.MediaHEIC())
	newPath := strings.TrimSuffix(m.Path, ".heic") + ".jpg"
	other := a.CreateMemory(t)
	a.CreateMedia(t, store.MediableMemory, other.ID, testkit.MediaPath(newPath))
	exec(t, a, `CREATE TRIGGER optimize_fails BEFORE UPDATE OF path ON media BEGIN SELECT RAISE(ABORT, 'recording fails'); END`)
	if err := optRun(o, m.ID); err == nil || !strings.Contains(err.Error(), "recording fails") {
		t.Fatalf("err = %v", err)
	}
	if _, ok := mediaFile(a, newPath); !ok {
		t.Error("the file another row names was removed")
	}
	if _, ok := mediaFile(a, m.Path); !ok {
		t.Error("the original was removed")
	}
}

// A payload that names no row is ErrBadJob; the job then fails at once.
func TestOptimize_BadPayload(t *testing.T) {
	_, o, conv := optApp(t)
	for _, p := range []string{``, `{}`, `{"media_id":"1"}`, `[1]`, `{"media_id":null}`} {
		if err := o.Run(context.Background(), 1, p); !errors.Is(err, media.ErrBadJob) {
			t.Errorf("%q: err = %v", p, err)
		}
	}
	if len(conv.Calls()) != 0 {
		t.Errorf("calls %q", conv.Calls())
	}
}

// enqueue queues the row's optimize_media job as memories.Create does.
func enqueue(t *testing.T, a *testkit.App, mediaID int64) {
	t.Helper()
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return store.EnqueueJob(tx.Context(), tx, "optimize_media", payload(mediaID), 2, a.Clock().Now())
	})
	if err != nil {
		t.Fatal(err)
	}
}

// soleJob is the app's one job.
func soleJob(t *testing.T, a *testkit.App) store.Job {
	t.Helper()
	var id int64
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT id FROM jobs`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	j, _, err := store.JobByID(context.Background(), a.Store.Read(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}
