package memories_test

import (
	"testing"

	"github.com/diegovogel/klog/internal/memories"
)

// TestSlug_Golden: Str::slug of every slugs.json name, and Str::ascii (its
// first step) on the way, so a failure shows which step moved. The cases
// cover both sides of voku's 64-byte path, keys of several characters,
// invalid UTF-8 and the names that slug to "" (D27).
func TestSlug_Golden(t *testing.T) {
	var g struct {
		Cases []struct {
			Name  string `json:"name"`
			In    gstr   `json:"in"`
			ASCII gstr   `json:"ascii"`
			Slug  gstr   `json:"slug"`
		} `json:"cases"`
	}
	loadGolden(t, "slugs.json", &g)
	if len(g.Cases) < 60 {
		t.Fatalf("slugs.json has %d cases", len(g.Cases))
	}
	for _, c := range g.Cases {
		if got := memories.ToASCII(string(c.In)); got != string(c.ASCII) {
			t.Errorf("%s: Str::ascii(%q) = %q, want %q", c.Name, c.In, got, c.ASCII)
		}
		if got := memories.Slug(string(c.In)); got != string(c.Slug) {
			t.Errorf("%s: Str::slug(%q) = %q, want %q", c.Name, c.In, got, c.Slug)
		}
	}
}
