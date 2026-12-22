package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/tools/internal/phptests"
)

// TestAssets_SameAsPHP fails when a copy in the Go tree differs from its
// PHP source, is missing, or has no source any more (architecture 3.5): run
// `go run ./tools/syncassets` from go/.
func TestAssets_SameAsPHP(t *testing.T) {
	module, err := moduleDir()
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Dir(module)
	if !phptests.PHPTreePresent(repo) {
		t.Skip("the PHP tree is gone; the copies are the source now")
	}
	diffs, err := syncAll(repo, module, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) > 0 {
		t.Fatalf("the copies are out of date; run `go run ./tools/syncassets` from go/:\n  %s", strings.Join(diffs, "\n  "))
	}
}

func TestSync_CopiesRemovesStaleAndSkipsLinksAndDotfiles(t *testing.T) {
	repo := t.TempDir()
	module := filepath.Join(repo, "go")
	write := func(p, content string) {
		t.Helper()
		full := filepath.Join(repo, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("resources/css/app.css", "a")
	write("resources/css/views/x.css", "b")
	write("resources/css/.hidden.css", "h")
	write("resources/css/.dir/y.css", "h")
	write("resources/js/app.js", "c")
	write("database/seeders/demo-assets/a.jpg", "j")
	write("outside.css", "secret")
	if err := os.Symlink(filepath.Join(repo, "outside.css"), filepath.Join(repo, "resources", "css", "link.css")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"sw.js", "robots.txt", "favicon.ico", "favicon.svg", "favicon-96x96.png", "apple-touch-icon.png", "icons/i.png", "index.php"} {
		write("public/"+f, f)
	}
	write("go/internal/web/assets/embed.go", "package assets")
	write("go/internal/web/assets/css/old.css", "stale")
	write("go/internal/web/assets/css/gone/old.css", "stale")
	write("go/internal/web/assets/js/app.js", "outdated")

	diffs, err := syncAll(repo, module, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) == 0 {
		t.Fatal("-check found no difference")
	}
	if _, err := syncAll(repo, module, true); err != nil {
		t.Fatal(err)
	}
	if diffs, err := syncAll(repo, module, false); err != nil || len(diffs) > 0 {
		t.Fatalf("after a sync: %v %v", diffs, err)
	}

	got, err := listFiles(filepath.Join(module, "internal", "web"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"assets/css/app.css", "assets/css/views/x.css", "assets/embed.go", "assets/js/app.js",
		"public/apple-touch-icon.png", "public/favicon-96x96.png", "public/favicon.ico", "public/favicon.svg",
		"public/icons/i.png", "public/robots.txt", "public/sw.js",
	}
	if !slices.Equal(got, want) {
		t.Errorf("files after the sync:\n got %v\nwant %v", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(module, "internal", "web", "assets", "js", "app.js")); string(b) != "c" {
		t.Errorf("js/app.js = %q, want the source", b)
	}
	if _, err := os.Stat(filepath.Join(module, "internal", "web", "assets", "css", "gone")); !os.IsNotExist(err) {
		t.Errorf("the emptied folder is still there: %v", err)
	}
}
