package memories

import (
	"context"
	"time"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/store"
)

// FindOrCreateChild is Child::findOrCreateByName: the name is trimmed (PHP's
// trim) and matched exactly, case included, against every child, trashed
// or not; a trashed match is restored, else a child is created with the
// trimmed name. Child names are not indexed, so nothing is reindexed.
func FindOrCreateChild(ctx context.Context, tx *store.Tx, name string, now time.Time) (store.Child, error) {
	name = sanitize.Trim(name)
	child, ok, err := store.ChildByNameWithTrashed(ctx, tx, name)
	if err != nil {
		return store.Child{}, err
	}
	if !ok {
		return store.CreateChild(ctx, tx, name, now)
	}
	if child.DeletedAt.Valid {
		if err := store.RestoreChild(ctx, tx, child.ID, now); err != nil {
			return store.Child{}, err
		}
		child.DeletedAt = store.Text{}
		child.UpdatedAt = store.NewText(store.FormatTime(now))
	}
	return child, nil
}
