package memories

import (
	"context"

	"github.com/diegovogel/klog/internal/store"
)

// Delete is Memory::deleteWithRelations in one Write (store.SoftDeleteMemory):
// the memory's live media, its live clippings with every live media row of
// each, then the memory are soft deleted and its search row removed. No
// file is touched. A missing memory is store.ErrNoMemory.
func Delete(ctx context.Context, d Deps, memoryID int64) error {
	now := d.Now()
	return d.DB.Write(ctx, func(tx *store.Tx) error {
		return store.SoftDeleteMemory(tx.Context(), tx, memoryID, now)
	})
}

// ForceDelete is Memory::forceDeleteWithRelations in one Write
// (store.ForceDeleteMemory), then the removal of the deleted media rows'
// files, only once the Write has committed. Like PHP it leaves behind the
// memory's trashed media, its trashed clippings with their media, and
// every media row of a live clipping after the first, with their files.
//
// A file that cannot be removed is logged and skipped, as Laravel's
// Storage::delete returns false without throwing; removed lists the paths
// (relative to media/) that are gone now, a file already missing
// included, or queued by d.Removals while a media backup holds the
// removal lock (they go when it ends). A missing memory is
// store.ErrNoMemory, with nothing removed.
func ForceDelete(ctx context.Context, d Deps, memoryID int64) (removed []string, err error) {
	var paths []string
	err = d.DB.Write(ctx, func(tx *store.Tx) error {
		var err error
		paths, err = store.ForceDeleteMemory(tx.Context(), tx, memoryID)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, p := range paths {
		if err := d.Removals.Remove(d.Data, "media/"+p); err != nil {
			d.logger().Warn("A deleted media row's file could not be removed", "memory_id", memoryID, "path", p, "error", err)
			continue
		}
		removed = append(removed, p)
	}
	return removed, nil
}
