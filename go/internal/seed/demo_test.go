package seed_test

import (
	"context"
	"image/jpeg"
	"slices"
	"testing"

	"github.com/diegovogel/klog/internal/seed"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

func deps(a *testkit.App) seed.Deps {
	return seed.Deps{Data: a.Data, Tmp: a.Tmp, Now: a.Clock().Now, Rand: a.Rand, Hash: a.Auth().HashPassword}
}

// demoSeed writes the demo as a reset does: hashes, photos, then the rows.
func demoSeed(t *testing.T, a *testkit.App, email string) {
	t.Helper()
	ctx := context.Background()
	d := deps(a)
	hashes, err := seed.HashDemo(ctx, d, "demo1234")
	if err != nil {
		t.Fatal(err)
	}
	now := a.Clock().Now()
	photos, err := seed.PlaceDemo(d, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Store.Write(ctx, func(tx *store.Tx) error {
		return seed.Demo(ctx, tx, seed.DemoInput{Email: email, Hashes: hashes, Photos: photos, Now: now})
	}); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, a *testkit.App, query string, args ...any) (n int) {
	t.Helper()
	if err := a.Store.Read().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func texts(t *testing.T, a *testkit.App, query string) (out []string) {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDemoSeeder_CreatesTheDemoFamily(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	demoSeed(t, a, a.Config.Demo.Email)
	u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), a.Config.Demo.Email)
	if err != nil || !ok || u.Role != store.RoleAdmin {
		t.Fatalf("demo account: %v %v %v", u.Role, ok, err)
	}
	if n := count(t, a, `SELECT count(*) FROM users`); n != 2 {
		t.Errorf("%d users", n)
	}
	if got := texts(t, a, `SELECT name FROM children ORDER BY name`); !slices.Equal(got, []string{"Mia", "Theo"}) {
		t.Errorf("children %v", got)
	}
}

func TestDemoSeeder_CreatesABelievableVariedFeed(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	demoSeed(t, a, a.Config.Demo.Email)
	for what, q := range map[string]string{
		"memories":               `SELECT count(*) FROM memories`,
		"memories with content":  `SELECT count(*) FROM memories WHERE content IS NOT NULL`,
		"memories with children": `SELECT count(DISTINCT memory_id) FROM child_memory`,
	} {
		if n := count(t, a, q); n <= 20 {
			t.Errorf("%d %s", n, what)
		}
	}
	if count(t, a, `SELECT count(*) FROM tags WHERE name = 'milestones'`) != 1 {
		t.Error("no milestones tag")
	}
	if n := count(t, a, `SELECT count(DISTINCT memory_id) FROM web_clippings`); n < 2 {
		t.Errorf("%d memories with a clipping", n)
	}
}

func TestDemoSeeder_AttachesRealImageFilesThatResolveOnDisk(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	demoSeed(t, a, a.Config.Demo.Email)
	paths := texts(t, a, `SELECT path FROM media WHERE type = 'image'`)
	if len(paths) == 0 {
		t.Fatal("no images")
	}
	for _, p := range paths {
		f, err := a.Data.Open("media/" + p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := jpeg.Decode(f); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		f.Close()
	}
}

func TestDemoSeeder_PinsScreenshotsOffSoAWipedFlagDoesNotDefaultThemBackOn(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	demoSeed(t, a, a.Config.Demo.Email)
	v, ok, err := store.Setting(context.Background(), a.Store.Read(), "screenshots_enabled")
	if err != nil || !ok || v != "false" {
		t.Errorf("screenshots_enabled: %q %v %v", v, ok, err)
	}
	if a.Screenshots().Enabled(context.Background()) {
		t.Error("screenshots are on")
	}
}

func TestDemoSeeder_OnlySeedsClippingURLsOnRealResolvableDomains(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo())
	demoSeed(t, a, a.Config.Demo.Email)
	if n := count(t, a, `SELECT count(*) FROM web_clippings WHERE url LIKE '%example.com%' OR url LIKE '%example.org%'`); n != 0 {
		t.Errorf("%d clippings on a placeholder domain", n)
	}
	if n := count(t, a, `SELECT count(*) FROM web_clippings`); n < 2 {
		t.Errorf("%d clippings", n)
	}
}

func TestDemoMode_DemoSeeding_SeedsWithoutCollisionWhenDEMOEMAILMatchesTheCoParentFixture(t *testing.T) {
	a := testkit.New(t, testkit.WithDemo(), testkit.WithEnv("KLOG_DEMO_EMAIL=alex@example.com"))
	demoSeed(t, a, a.Config.Demo.Email)
	if n := count(t, a, `SELECT count(*) FROM users`); n != 2 {
		t.Errorf("%d users", n)
	}
	u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), "alex@example.com")
	if err != nil || !ok || u.Role != store.RoleAdmin {
		t.Errorf("alex@example.com: %v %v %v", u.Role, ok, err)
	}
}
