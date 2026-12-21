// Package memories is the memories domain: the feed, creating and deleting
// memories, and the tag and child lookups (architecture section 1). Every
// write goes through internal/store's mutators, so the search index stays
// in step (architecture 4.5); files are reached only through the data
// folder's *os.Root.
package memories

import (
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/diegovogel/klog/internal/media"
	"github.com/diegovogel/klog/internal/store"
)

// Deps is what the writers need: the database, the data folder (media
// files live under media/), the clock, the random source (upload names)
// and the logger.
type Deps struct {
	DB     *store.DB
	Data   *os.Root
	Now    func() time.Time
	Rand   io.Reader
	Logger *slog.Logger
	// Removals removes every file under media/ (architecture 4.6).
	Removals *media.Removals
}

func (d Deps) logger() *slog.Logger {
	if d.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return d.Logger
}
