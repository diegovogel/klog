package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/store"
)

// reindexTimeout bounds `klog search reindex`, one transaction over every
// memory.
const reindexTimeout = 10 * time.Minute

// runSearch is `klog search reindex` (architecture 12), in place of
// search:reindex (ReindexSearch.php). Like the memories command it opens the
// database without the data folder's lock and without migrating, so it runs
// beside a live server, whose writes wait for it. The index is rebuilt and
// then checked in one transaction, so a failure leaves the old index.
func runSearch(ctx context.Context, env *environment, args []string) error {
	if len(args) != 1 || args[0] != "reindex" {
		return errUsage
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{LogOut: env.io.Err})
	if err != nil {
		return err
	}
	err = searchReindex(ctx, a, env.io)
	if closeErr := a.Close(context.Background()); err == nil {
		err = closeErr
	}
	return err
}

func searchReindex(ctx context.Context, a *app.App, stdio IO) error {
	fmt.Fprintln(stdio.Out, "Rebuilding search index...")
	var n int
	err := a.Store.WriteFor(ctx, reindexTimeout, func(tx *store.Tx) (err error) {
		if n, err = store.RebuildSearchIndex(tx.Context(), tx); err != nil {
			return err
		}
		return store.CheckSearchIndex(tx.Context(), tx)
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(stdio.Out, "Indexed %d memories.\n", n)
	return nil
}
