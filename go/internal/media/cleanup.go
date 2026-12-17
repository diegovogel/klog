package media

import (
	"context"
	"fmt"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// CompletedUploadTTL is how long a completed session is kept after it
// completed (UploadCleanupService::COMPLETED_SESSION_DAYS).
const CompletedUploadTTL = 7 * 24 * time.Hour

// cleanupPage is how many expired sessions one query lists, as eachById's
// default chunk.
var cleanupPage = 1000

// CleanupReport is what Cleanup did.
type CleanupReport struct {
	// Deleted is the number of session rows deleted.
	Deleted int
	// KeptFiles is the number of assembled files kept because a media
	// row, trashed included, uses them (D9).
	KeptFiles int
	// Skipped is the number of expired sessions left for the next run:
	// their lock stayed held for the whole lock wait, or a request is
	// assembling them.
	Skipped int
}

// Cleanup is UploadCleanupService::run: every incomplete session created
// more than ttl ago (the configured session TTL) and every completed one
// completed more than CompletedUploadTTL ago loses its row, its chunk
// folder, and its assembled file unless a media row, trashed included,
// uses that path (D9). The rows are walked in id order, as eachById does.
//
// Each session is handled under its keyed mutex, so it never interleaves
// with a chunk being stored or a cancel. One Write deletes the row only
// while it is still expired (an attach that took it, or the chunk that
// completed it, since the walk read it, leaves it alone) and checks the
// media rows in the same transaction; the files go after the commit. The
// single writer orders that Write with an attach's (which deletes the row
// it takes), so the cleanup never removes a file an attach just claimed,
// where PHP checks the media rows and deletes in separate steps.
//
// Two Go-only rules keep an upload in flight safe: a session whose lock
// stays held for the whole lock wait is skipped with a warning (PHP takes
// no lock), and so is a session whose completing chunk holds the
// store.UploadAssemblingKey marker (assembly runs after the lock, and
// removing its parts under it would fail an upload the user just
// finished). Both are left for the next run. A file that cannot be
// removed is logged, as the cancel does.
func (u *Uploads) Cleanup(ctx context.Context, ttl time.Duration) (CleanupReport, error) {
	now := u.Now()
	expiry := store.UploadExpiry{IncompleteBefore: now.Add(-ttl), CompletedBefore: now.Add(-CompletedUploadTTL)}
	var report CleanupReport
	after := ""
	for {
		page, err := store.ExpiredUploads(ctx, u.DB.Read(), expiry, after, cleanupPage)
		if err != nil {
			return report, err
		}
		for _, s := range page {
			if err := u.cleanupOne(ctx, s.ID, expiry, &report); err != nil {
				return report, err
			}
		}
		if len(page) < cleanupPage {
			return report, nil
		}
		after = page[len(page)-1].ID
	}
}

// cleanupOne deletes one expired session and its files.
func (u *Uploads) cleanupOne(ctx context.Context, id string, expiry store.UploadExpiry, report *CleanupReport) error {
	unlock, err := u.lock(ctx, id)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		report.Skipped++
		u.logger().Warn("An expired upload session was left for the next cleanup", "upload_id", id, "error", err.Error())
		return nil
	}
	defer unlock()
	var path store.Text
	var deleted, assembling, inUse bool
	err = u.DB.Write(ctx, func(tx *store.Tx) error {
		c := tx.Context()
		var err error
		if _, assembling, err = store.GetKV(c, tx, store.UploadAssemblingKey(id), u.Now()); err != nil || assembling {
			return err
		}
		if path, deleted, err = store.DeleteExpiredUpload(c, tx, id, expiry); err != nil || !deleted {
			return err
		}
		if store.Truthy(path) {
			inUse, err = store.MediaPathInUse(c, tx, path.V)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("media: cleaning up upload session %s: %w", id, err)
	}
	if assembling {
		report.Skipped++
		u.logger().Warn("An expired upload session being assembled was left for the next cleanup", "upload_id", id)
		return nil
	}
	if !deleted {
		return nil
	}
	report.Deleted++
	// The id becomes a path only when it is a UUID, as every id the app
	// makes is; an imported row with another id loses its row only.
	if sessionID(id) {
		u.remove(chunkFolder(id))
	} else {
		u.logger().Warn("An expired upload session's id is not a UUID, so its chunk folder was not looked for",
			"upload_id", id)
	}
	switch {
	case !store.Truthy(path):
	case inUse:
		report.KeptFiles++
	default:
		u.remove("media/" + path.V)
	}
	return nil
}
