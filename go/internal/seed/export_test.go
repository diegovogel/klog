package seed

import (
	"context"

	"github.com/diegovogel/klog/internal/store"
)

// The developer's sub-seeders, which only the tests run alone.
func SeedMemories(ctx context.Context, db *store.DB, d Deps) error {
	return newDevSeeder(db, d).memories(ctx)
}

func SeedClippings(ctx context.Context, db *store.DB, d Deps) error {
	return newDevSeeder(db, d).clippings(ctx)
}

func SeedMedia(ctx context.Context, db *store.DB, d Deps) error {
	return newDevSeeder(db, d).media(ctx)
}

func SeedTags(ctx context.Context, db *store.DB, d Deps) error { return newDevSeeder(db, d).tags(ctx) }
