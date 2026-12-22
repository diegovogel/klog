// Package seed writes made-up data: the public demo's (a port of
// database/seeders/DemoSeeder.php) and a developer's (DatabaseSeeder and the
// seeders it calls). It decides nothing about when: internal/app refuses a
// reset outside demo mode, and `klog seed` asks first.
package seed

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/diegovogel/klog/internal/store"
)

// Deps are what the seeders reach the world through.
type Deps struct {
	Data *os.Root // the data folder
	Tmp  string   // a folder of the data folder's tmp/, PlaceDemo's spool
	Now  func() time.Time
	Rand io.Reader
	Hash func(ctx context.Context, password string) (string, error)
}

// WipeAll empties every table but the schema's version.
func WipeAll(ctx context.Context, tx *store.Tx) error {
	if err := store.DeleteAllMemories(ctx, tx); err != nil {
		return err
	}
	return store.DeleteAllRecords(ctx, tx)
}
