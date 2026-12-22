package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// A context that ends inside a Write rolls the transaction back under the
// callback. What the Write returns still says so, or a client that left
// would look like a failure and be mailed.
func TestWrite_ACutTransactionSaysItsContextEnded(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "klog.sqlite"), sqlite.Default,
		store.Options{Migrate: true, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, returnIt := range map[string]bool{"at the commit": false, "at a statement": true} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := db.Write(ctx, func(tx *store.Tx) error {
				cancel()
				// database/sql rolls back on its own goroutine.
				var err error
				for deadline := time.Now().Add(10 * time.Second); !errors.Is(err, sql.ErrTxDone); {
					if time.Now().After(deadline) {
						t.Fatalf("the transaction was not rolled back: %v", err)
					}
					_, err = tx.ExecContext(context.Background(), `SELECT 1`)
					time.Sleep(time.Millisecond)
				}
				if returnIt {
					return err
				}
				return nil
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Write: %v", err)
			}
		})
	}
}
