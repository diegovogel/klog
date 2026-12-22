package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// Conversions are the two conversions the optimize_media job runs:
// *Converter, or a fake in tests (the PHP tests mock
// MediaOptimizationService the same way).
type Conversions interface {
	Image(ctx context.Context, in, out string) (ImageResult, error)
	Video(ctx context.Context, in, out, mime string) (VideoResult, error)
}

// Optimizer is the optimize_media job (OptimizeMedia.php with
// MediaOptimizationService's convertImage and optimizeVideo around the
// converter): it converts a pending media row's HEIC, HEIF or AVIF to JPEG
// and its MOV or WebM to MP4, and records the result.
//
// The conversion writes into the job's own work folder under tmp/; the
// output is renamed into the original's folder as <filename>.jpg or
// <filename>.mp4 (the filename column never changes) and recorded in one
// Write; the original is removed after that commits. A row deleted for
// good while it converted (the Write finds no row) leaves no converted
// file behind; a row trashed meanwhile is updated, as PHP's save() is.
type Optimizer struct {
	DB *store.DB
	// Data is the data folder; Conv reads and writes through the same one.
	Data   *os.Root
	Conv   Conversions
	Now    func() time.Time
	Logger *slog.Logger
	// Removals removes the original after the commit, and a converted
	// file no row names.
	Removals *Removals
	// WorkDir is the folder under tmp/ (data-root-relative) that holds
	// each job's work folder, <WorkDir>/<job id>, made for the attempt
	// and removed after it.
	WorkDir string
}

// ErrBadJob is an optimize_media payload that names no media row: no
// attempt can do better, so the job fails at once.
var ErrBadJob = errors.New("media: the optimize_media payload names no media row")

// ErrUnconvertible is a row whose filename cannot name a converted file
// (Go-only, register D75): no attempt can do better, so the job fails at
// once.
var ErrUnconvertible = errors.New("media: the row cannot be converted")

// conversionError is MediaConversionException: a failed conversion. Its text
// is the cause, which the error log and jobs.last_error keep, and the mail
// gets one sentence that names no file, path or program output, so odd files
// make no new mails (D140).
type conversionError struct {
	err   error
	media store.Media
}

func (e *conversionError) Error() string { return e.err.Error() }
func (e *conversionError) Unwrap() error { return e.err }

// LogAttrs is MediaConversionException's context: the worker's report names
// the file in the log at any level, and the mail takes only the error.
func (e *conversionError) LogAttrs() []slog.Attr {
	return []slog.Attr{slog.Int64("media_id", e.media.ID), slog.String("path", e.media.Path)}
}

// Mailed is MediaConversionException's message.
func (e *conversionError) Mailed() string {
	return "A photo or video could not be converted; the server log says which file and why."
}

// finishTimeout bounds the Write that records a finished conversion. It
// runs even when the worker is stopping, so a conversion that took
// minutes is not thrown away for a stop that came at its end (serve waits
// for the stopped worker only app.DefaultWorkerStop, 5 s, before it
// closes the database).
const finishTimeout = 30 * time.Second

// The optimize_media job: what EnqueueOptimize queues and mediaID reads.
const (
	// OptimizeJobKind is its kind.
	OptimizeJobKind = "optimize_media"
	// optimizeJobAttempts is OptimizeMedia.php's $tries (architecture 8.1).
	optimizeJobAttempts = 2
)

// EnqueueOptimize queues the job for a media row that needs converting, in
// the caller's Write, so the row and its job commit together.
func EnqueueOptimize(ctx context.Context, tx *store.Tx, mediaID int64, now time.Time) error {
	payload := fmt.Sprintf(`{"media_id":%d}`, mediaID)
	return store.EnqueueJob(ctx, tx, OptimizeJobKind, payload, optimizeJobAttempts, now)
}

// mediaID reads the job's payload, {"media_id": N}.
func mediaID(payload string) (int64, bool) {
	var p struct {
		MediaID *int64 `json:"media_id"`
	}
	if json.Unmarshal([]byte(payload), &p) != nil || p.MediaID == nil {
		return 0, false
	}
	return *p.MediaID, true
}

// Run is OptimizeMedia::handle for one attempt of job jobID. A row that
// is gone (or trashed) or already complete is left alone; a failed one
// is tried again. Otherwise the row is set processing, then converted, or
// set complete when its type needs no conversion. A failure is logged as a
// warning that names the file, as PHP logs it, and returned: the worker
// reports it, once for the attempt, and retries it, or fails the job and
// runs Failed. An attempt the worker's shutdown stopped is not logged: the
// worker queues it again, as Laravel's worker never runs a job it is told to
// stop. ErrToolMissing (the server cannot convert at all), ErrBadJob and
// ErrUnconvertible are still found in the returned error, for the caller to
// fail the job at once.
func (o *Optimizer) Run(ctx context.Context, jobID int64, payload string) error {
	id, ok := mediaID(payload)
	if !ok {
		return fmt.Errorf("%w: %q", ErrBadJob, payload)
	}
	m, found, err := store.MediaByID(ctx, o.DB.Read(), id)
	if err != nil || !found || m.ProcessingStatus == store.ProcessingComplete {
		return err
	}
	if err := o.setStatus(ctx, m.ID, store.ProcessingProcessing); err != nil {
		return err
	}
	switch {
	case NeedsImageConversion(m.MimeType):
		err = o.convertImage(ctx, jobID, m)
	case NeedsVideoOptimization(m.MimeType):
		err = o.optimizeVideo(ctx, jobID, m)
	default:
		err = o.setStatus(ctx, m.ID, store.ProcessingComplete)
	}
	// Canceled is the shutdown; DeadlineExceeded (the job's 1200 s) is a
	// failure and is logged.
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		o.Logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelWarn, fmt.Sprintf("Media optimization failed for Media #%d", m.ID),
			slog.String("error", err.Error()), slog.String("path", m.Path), slog.String("mime_type", m.MimeType))
		// A missing tool's text is fixed and says what to install.
		if !errors.Is(err, ErrToolMissing) {
			return &conversionError{err, m}
		}
	}
	return err
}

// Failed is OptimizeMedia::failed, in the Write that fails the job: the
// row, when it is still live, is marked failed.
func (o *Optimizer) Failed(ctx context.Context, tx *store.Tx, payload string) error {
	id, ok := mediaID(payload)
	if !ok {
		return nil
	}
	_, err := store.SetLiveMediaStatus(ctx, tx, id, store.ProcessingFailed, o.Now())
	return err
}

func (o *Optimizer) setStatus(ctx context.Context, id int64, s store.ProcessingStatus) error {
	return o.DB.Write(ctx, func(tx *store.Tx) error {
		_, err := store.SetMediaStatus(ctx, tx, id, s, o.Now())
		return err
	})
}

// convertImage is MediaOptimizationService::convertImage.
func (o *Optimizer) convertImage(ctx context.Context, jobID int64, m store.Media) error {
	newPath, err := convertedPath(m, "jpg")
	if err != nil {
		return err
	}
	work, done, err := o.workFolder(jobID)
	if err != nil {
		return err
	}
	defer done()
	out := work + "/out.jpg"
	if _, err := o.Conv.Image(ctx, "media/"+m.Path, out); err != nil {
		return err
	}
	return o.finish(ctx, m, out, newPath, func(tx *store.Tx, size int64) (bool, error) {
		return store.FinishImageConversion(tx.Context(), tx, m.ID, newPath, size, o.Now())
	})
}

// optimizeVideo is MediaOptimizationService::optimizeVideo.
func (o *Optimizer) optimizeVideo(ctx context.Context, jobID int64, m store.Media) error {
	newPath, err := convertedPath(m, "mp4")
	if err != nil {
		return err
	}
	work, done, err := o.workFolder(jobID)
	if err != nil {
		return err
	}
	defer done()
	out := work + "/out.mp4"
	res, err := o.Conv.Video(ctx, "media/"+m.Path, out, m.MimeType)
	if len(res.UndecodableAudio) > 0 {
		o.Logger.LogAttrs(context.WithoutCancel(ctx), slog.LevelWarn,
			fmt.Sprintf("Video for Media #%d has no decodable audio track; converted without sound", m.ID),
			slog.Any("codecs", res.UndecodableAudio))
	}
	if err != nil {
		return err
	}
	metadata := videoMetadata(res)
	return o.finish(ctx, m, out, newPath, func(tx *store.Tx, size int64) (bool, error) {
		return store.FinishVideoConversion(tx.Context(), tx, m.ID, newPath, size, metadata, o.Now())
	})
}

// workFolder makes the job's work folder, empty, and returns it with the
// function that removes it.
func (o *Optimizer) workFolder(jobID int64) (string, func(), error) {
	work := o.WorkDir + "/" + strconv.FormatInt(jobID, 10)
	if !underDir(work, "tmp") {
		return "", nil, fmt.Errorf("media: work folder %q is not inside tmp/", work)
	}
	if err := o.Data.RemoveAll(work); err != nil {
		return "", nil, fmt.Errorf("media: emptying the work folder: %w", err)
	}
	if err := o.Data.MkdirAll(work, 0o700); err != nil {
		return "", nil, fmt.Errorf("media: work folder: %w", err)
	}
	return work, func() {
		if err := o.Data.RemoveAll(work); err != nil {
			o.Logger.Warn("A conversion's work folder could not be removed", "folder", work, "error", err.Error())
		}
	}, nil
}

// finish moves the converted file at out into media/ as newPath (beside
// the original, over any file of that name, as PHP writes it) and records
// it with write, which reports whether the row was still there. A file
// another row names (trashed rows included; pre-D9 duplicates) is never
// removed: not the original, not a discarded output (the D9 rule of
// cancel and cleanup).
func (o *Optimizer) finish(ctx context.Context, m store.Media, out, newPath string, write func(tx *store.Tx, size int64) (bool, error)) error {
	dest := path.Join("media", newPath)
	fi, err := o.Data.Lstat(out)
	if err != nil {
		return fmt.Errorf("media: the converted file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("media: the converted file %s is not a regular file", out)
	}
	// The converter already writes 0600 (architecture 9.2); this holds for
	// any Conversions.
	if err := o.Data.Chmod(out, 0o600); err != nil {
		return fmt.Errorf("media: the converted file: %w", err)
	}
	// Its bytes are on disk before the original, the only other copy, is
	// removed.
	if err := syncFile(o.Data, out); err != nil {
		return err
	}
	// Every attempt writes this same name. A removal an earlier one queued
	// for it, while a backup held the lock, would take the new file later.
	o.Removals.Forget(dest)
	if err := o.Data.Rename(out, dest); err != nil {
		return fmt.Errorf("media: moving the converted file into place: %w", err)
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	// kept: the row was there and now names newPath. inUse: another row
	// names the file that is not kept (the original when kept, else the
	// converted file).
	var kept, inUse bool
	err = SyncFolders(o.Data, []string{newPath})
	if err == nil {
		err = o.DB.Write(wctx, func(tx *store.Tx) error {
			var err error
			if kept, err = write(tx, fi.Size()); err != nil {
				return err
			}
			other := newPath
			if kept {
				other = m.Path
			}
			inUse, err = store.MediaPathInUse(tx.Context(), tx, other)
			return err
		})
	}
	if err != nil {
		// The row still names the original; the converted file is no
		// row's (unless it replaced the original, which then stays, or
		// another row's file, or that cannot be told).
		if newPath != m.Path {
			if used, uerr := store.MediaPathInUse(wctx, o.DB.Read(), newPath); uerr == nil && !used {
				o.remove(dest)
			}
		}
		return fmt.Errorf("media: recording the conversion: %w", err)
	}
	if !kept {
		o.Logger.Info(fmt.Sprintf("Media #%d was deleted while it converted; the converted file is not kept", m.ID))
		if !inUse {
			o.remove(dest)
		}
		return nil
	}
	if newPath != m.Path && !inUse {
		o.remove(path.Join("media", m.Path))
	}
	return nil
}

// remove removes a file under media/ now, or queues it while a backup
// holds the removals lock; the worker never waits for a backup. A failure
// is logged, as PHP's delete() reports it only by returning false.
func (o *Optimizer) remove(name string) {
	if err := o.Removals.Remove(o.Data, name); err != nil {
		o.Logger.Warn("A file could not be removed after a conversion", "name", name, "error", err.Error())
	}
}

// convertedPath is the converted file's path, relative to media/:
// dirname($media->path).'/'.$media->filename.'.'.ext. The filename must be
// a plain name (uploads store a UUID), since programs are given the path
// and a row may have been imported or edited by hand.
func convertedPath(m store.Media, ext string) (string, error) {
	if !plainName(m.Filename) {
		return "", fmt.Errorf("%w: filename %q of Media #%d cannot name a converted file", ErrUnconvertible, m.Filename, m.ID)
	}
	return path.Dir(m.Path) + "/" + m.Filename + "." + ext, nil
}

// plainName is ASCII letters, digits, '-', '_' and '.', not starting with
// '.', at most 200 bytes.
func plainName(s string) bool {
	if s == "" || len(s) > 200 || s[0] == '.' {
		return false
	}
	for _, c := range []byte(s) {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// videoMetadata is the metadata column optimizeVideo stores, as Laravel's
// array cast encodes it (json_encode, no flags): {"width":W,"height":H,
// "duration":D or null}.
func videoMetadata(r VideoResult) string {
	d := "null"
	if r.Duration != nil {
		d = phpJSONFloat(*r.Duration)
	}
	return fmt.Sprintf(`{"width":%d,"height":%d,"duration":%s}`, r.Width, r.Height, d)
}

// phpJSONFloat is json_encode of a float with PHP's serialize_precision -1:
// the shortest digits that read back the same, with no ".0" on a whole
// number, and exponent form (1.0e-5, 1.5e+17) below 1e-4 or from 1e17.
// NaN and infinities, which json_encode refuses, are null.
func phpJSONFloat(d float64) string {
	if math.IsNaN(d) || math.IsInf(d, 0) {
		return "null"
	}
	e := strconv.FormatFloat(d, 'e', -1, 64)
	mant, exp, _ := strings.Cut(e, "e")
	x, _ := strconv.Atoi(exp)
	if d == 0 || (x >= -4 && x <= 16) {
		return strconv.FormatFloat(d, 'f', -1, 64)
	}
	if !strings.Contains(mant, ".") {
		mant += ".0"
	}
	sign := "+"
	if x < 0 {
		sign, x = "-", -x
	}
	return mant + "e" + sign + strconv.Itoa(x)
}
