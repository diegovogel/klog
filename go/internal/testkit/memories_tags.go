package testkit

import (
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/sanitize"
)

// Tags attaches tags by name, in this order, as TagPairs does, with each
// slug computed the way Tag::findOrCreateByName keys it: the trimmed name's
// memories.Slug. A tag that already has the slug (trashed or not) is
// reused under its own name.
func Tags(names ...string) MemoryOption {
	pairs := make([]string, 0, 2*len(names))
	for _, name := range names {
		name = sanitize.Trim(name)
		pairs = append(pairs, name, memories.Slug(name))
	}
	return TagPairs(pairs...)
}
