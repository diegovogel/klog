package seed_test

import (
	"context"
	"image/jpeg"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/seed"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// devSeeded is an app after `klog seed` on an empty database.
func devSeeded(t *testing.T) *testkit.App {
	t.Helper()
	a := testkit.New(t)
	if err := seed.Dev(context.Background(), a.Store, deps(a)); err != nil {
		t.Fatal(err)
	}
	return a
}

// ran is an app after some of the sub-seeders, in the order given.
func ran(t *testing.T, seeders ...func(context.Context, *store.DB, seed.Deps) error) *testkit.App {
	t.Helper()
	a := testkit.New(t)
	for _, s := range seeders {
		if err := s(context.Background(), a.Store, deps(a)); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func atLeastOne(t *testing.T, a *testkit.App, what, query string) {
	t.Helper()
	if count(t, a, query) == 0 {
		t.Errorf("no %s", what)
	}
}

const (
	withClippingsSQL = `SELECT count(*) FROM memories m WHERE EXISTS (SELECT 1 FROM web_clippings w WHERE w.memory_id = m.id)`
	memoryMediaSQL   = `SELECT count(*) FROM media WHERE mediable_type = 'memory'`
)

func TestDatabaseSeeder_SeedsAllRelatedData(t *testing.T) {
	a := devSeeded(t)
	atLeastOne(t, a, "memories", `SELECT count(*) FROM memories`)
	atLeastOne(t, a, "tags", `SELECT count(*) FROM tags`)
	atLeastOne(t, a, "media", `SELECT count(*) FROM media`)

	// The administrator is DatabaseSeeder's, and the other account a member.
	admin, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), seed.AdminEmail)
	if err != nil || !ok || admin.Role != store.RoleAdmin {
		t.Fatalf("administrator: %v %v %v", admin.Role, ok, err)
	}
	if n := count(t, a, `SELECT count(*) FROM users`); n != 2 {
		t.Errorf("%d users", n)
	}
	for _, name := range []string{"sample-image-landscape.jpg", "sample-image-portrait.jpg"} {
		f, err := a.Data.Open("media/" + name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := jpeg.Decode(f); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A second run stops at its first write.
	before := count(t, a, `SELECT count(*) FROM memories`)
	if err := seed.Dev(context.Background(), a.Store, deps(a)); err == nil {
		t.Error("a second seed succeeded")
	}
	if n := count(t, a, `SELECT count(*) FROM memories`); n != before {
		t.Errorf("%d memories after the second seed, %d before", n, before)
	}
}

func TestDatabaseSeeder_CreatesMemoriesWithAssociatedWebClippings(t *testing.T) {
	atLeastOne(t, devSeeded(t), "memory with a clipping", withClippingsSQL)
}

func TestDatabaseSeeder_CreatesMemoriesWithAssociatedTags(t *testing.T) {
	atLeastOne(t, devSeeded(t), "memory with a tag", `SELECT count(*) FROM memory_tag`)
}

func TestDatabaseSeeder_CreatesMemoriesWithAssociatedMedia(t *testing.T) {
	atLeastOne(t, devSeeded(t), "memory with media", memoryMediaSQL)
}

func TestMediaSeeder_WhenMemoriesExist_CreatesMediaAttachedToMemories(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedMedia)
	atLeastOne(t, a, "media", `SELECT count(*) FROM media`)
	atLeastOne(t, a, "media of a memory", memoryMediaSQL)
}

func TestMediaSeeder_WhenMemoriesExist_EnsuresMemoriesWithoutContentAlwaysHaveMedia(t *testing.T) {
	a := testkit.New(t)
	for range 10 {
		a.CreateMemory(t)
	}
	if n := count(t, a, `SELECT count(*) FROM memories WHERE content IS NULL`); n != 10 {
		t.Fatalf("%d memories without content", n)
	}
	if err := seed.SeedMedia(context.Background(), a.Store, deps(a)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, a, `SELECT count(*) FROM memories m WHERE content IS NULL AND NOT EXISTS
(SELECT 1 FROM media WHERE mediable_type = 'memory' AND mediable_id = m.id)`); n != 0 {
		t.Errorf("%d memories without content or media", n)
	}
}

func TestMediaSeeder_WhenWebClippingsExist_CreatesAScreenshotForEachWebClipping(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedClippings, seed.SeedMedia)
	atLeastOne(t, a, "clippings", `SELECT count(*) FROM web_clippings`)
	if n := count(t, a, `SELECT count(*) FROM web_clippings w WHERE NOT EXISTS
(SELECT 1 FROM media WHERE mediable_type = 'web_clipping' AND mediable_id = w.id)`); n != 0 {
		t.Errorf("%d clippings without a screenshot", n)
	}
}

func TestMemorySeeder_Creates400Memories(t *testing.T) {
	a := ran(t, seed.SeedMemories)
	if n := count(t, a, `SELECT count(*) FROM memories`); n != 400 {
		t.Errorf("%d memories", n)
	}
	// On an empty database it adds both users itself.
	if n := count(t, a, `SELECT count(*) FROM users`); n != 2 {
		t.Errorf("%d users", n)
	}
}

func TestMemorySeeder_CreatesMemoriesWithMemoryDateSpanning400Days(t *testing.T) {
	a := ran(t, seed.SeedMemories)
	dates := texts(t, a, `SELECT min(memory_date) FROM memories UNION ALL SELECT max(memory_date) FROM memories`)
	var ends [2]time.Time
	for i, s := range dates {
		var err error
		if ends[i], err = time.Parse(time.DateTime, s); err != nil {
			t.Fatal(err)
		}
	}
	if days := int(ends[1].Sub(ends[0]).Round(24*time.Hour) / (24 * time.Hour)); days != 399 {
		t.Errorf("%d days between %v", days, dates)
	}
}

func TestMemorySeeder_CreatesMemoriesWithTitleAndContentFromFactory(t *testing.T) {
	a := ran(t, seed.SeedMemories)
	if n := count(t, a, `SELECT count(*) FROM memories WHERE title IS NULL OR title = '' OR content IS NULL`); n != 0 {
		t.Errorf("%d memories without a title or content", n)
	}
}

func TestTagSeeder_WhenMemoriesExist_CreatesTagsProportionalToMemoryCount(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedTags)
	if n := count(t, a, `SELECT count(*) FROM tags`); n != 40 {
		t.Errorf("%d tags for 400 memories", n)
	}
}

func TestTagSeeder_WhenMemoriesExist_Attaches05TagsToEachMemory(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedTags)
	if n := count(t, a, `SELECT coalesce(max(n), 0) FROM (SELECT count(*) AS n FROM memory_tag GROUP BY memory_id)`); n < 1 || n > 5 {
		t.Errorf("the most tags on a memory: %d", n)
	}
}

func TestTagSeeder_WhenMemoriesExist_CreatesTagsWithUniqueNames(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedTags)
	if all, unique := count(t, a, `SELECT count(*) FROM tags`), count(t, a, `SELECT count(DISTINCT name) FROM tags`); all != unique || all == 0 {
		t.Errorf("%d tags, %d names", all, unique)
	}
}

func TestWebClippingSeeder_WhenMemoriesExist_CreatesWebClippingsAttachedToMemories(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedClippings)
	atLeastOne(t, a, "clippings", `SELECT count(*) FROM web_clippings`)
	if n := count(t, a, `SELECT count(*) FROM web_clippings w WHERE NOT EXISTS
(SELECT 1 FROM memories WHERE id = w.memory_id)`); n != 0 {
		t.Errorf("%d clippings without a memory", n)
	}
	// Only addresses that lead nowhere interesting.
	if n := count(t, a, `SELECT count(*) FROM web_clippings WHERE url NOT LIKE 'https://example.com/%'`); n != 0 {
		t.Errorf("%d clippings elsewhere", n)
	}
}

func TestWebClippingSeeder_WhenMemoriesExist_Attaches13ClippingsPerMemoryThatHasClippings(t *testing.T) {
	a := ran(t, seed.SeedMemories, seed.SeedClippings)
	if low, high := count(t, a, `SELECT coalesce(min(n), 0) FROM (SELECT count(*) AS n FROM web_clippings GROUP BY memory_id)`),
		count(t, a, `SELECT coalesce(max(n), 0) FROM (SELECT count(*) AS n FROM web_clippings GROUP BY memory_id)`); low < 1 || high > 3 {
		t.Errorf("between %d and %d clippings", low, high)
	}
}
