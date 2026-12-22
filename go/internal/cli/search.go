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
// search:reindex (ReindexSearch.php). Like the memories command it runs
// beside a live server (withApp). The index is rebuilt and then checked in
// one transaction, so a failure leaves the old index. That transaction holds
// the write lock: a server's writes wait for it, and every page request ends
// by writing its session, so pages wait too and answer 500 once the wait
// passes the busy timeout (5 s, D83).
func runSearch(ctx context.Context, env *environment, args []string) error {
	if len(args) != 1 || args[0] != "reindex" {
		return errUsage
	}
	return env.withApp(ctx, func(a *app.App) error {
		return searchReindex(ctx, a, env.io)
	})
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
