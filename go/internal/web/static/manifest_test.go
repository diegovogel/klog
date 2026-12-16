package static

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/diegovogel/klog/internal/web/assets"
)

// assetTree is tests/Feature/AssetManifestTest.php's beforeEach: two asset
// folders and a file outside them, in a temporary folder.
func assetTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"css/app.css":             `@import "components/card.css";`,
		"css/components/card.css": `.card { color: red; }`,
		"js/app.js":               `import './lib/http.js'`,
		"js/lib/http.js":          `export const answer = 42`,
		"secret.txt":              `outside the asset folders`,
	} {
		writeFile(t, filepath.Join(root, name), body)
	}
	return root
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func manifestOf(t *testing.T, fsys fs.FS) *Manifest {
	t.Helper()
	m, err := NewManifest(fsys)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAssetManifest_AssetVersion_Is16LowercaseHexCharacters(t *testing.T) {
	v := manifestOf(t, os.DirFS(assetTree(t))).Version()
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(v) {
		t.Fatalf("version %q", v)
	}
}

func TestAssetManifest_AssetVersion_IsStableBetweenCallsAndBetweenInstances(t *testing.T) {
	root := assetTree(t)
	m := manifestOf(t, os.DirFS(root))
	if m.Version() != m.Version() {
		t.Fatal("two calls differ")
	}
	if other := manifestOf(t, os.DirFS(root)).Version(); other != m.Version() {
		t.Fatalf("two instances differ: %s, %s", other, m.Version())
	}
}

func TestAssetManifest_AssetVersion_HashesEachPathAndItsContentsInByteOrderOfThePaths(t *testing.T) {
	sum := sha256.Sum256([]byte("css/app.css\x00" + `@import "components/card.css";` + "\x00" +
		"css/components/card.css\x00" + `.card { color: red; }` + "\x00" +
		"js/app.js\x00" + `import './lib/http.js'` + "\x00" +
		"js/lib/http.js\x00" + `export const answer = 42` + "\x00"))
	want := hex.EncodeToString(sum[:])[:16]
	if got := manifestOf(t, os.DirFS(assetTree(t))).Version(); got != want {
		t.Fatalf("version %s, want %s", got, want)
	}

	// Byte order, not walk order: js/lib.js sorts after js/lib/http.js.
	m := manifestOf(t, fstest.MapFS{
		"js/lib.js":      {Data: []byte("a")},
		"js/lib/http.js": {Data: []byte("b")},
		"js/lib-x.js":    {Data: []byte("c")},
	})
	if got, want := m.Files(), []string{"js/lib-x.js", "js/lib.js", "js/lib/http.js"}; !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
}

func TestAssetManifest_AssetVersion_ChangesWhenTheContentOfAFileChanges(t *testing.T) {
	for _, c := range []struct{ name, file string }{
		{"entry stylesheet", "css/app.css"},
		{"nested stylesheet", "css/components/card.css"},
		{"entry script", "js/app.js"},
		{"nested script", "js/lib/http.js"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := assetTree(t)
			before := manifestOf(t, os.DirFS(root)).Version()
			f, err := os.OpenFile(filepath.Join(root, c.file), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString("\n/* changed */"); err != nil {
				t.Fatal(err)
			}
			f.Close()
			if after := manifestOf(t, os.DirFS(root)).Version(); after == before {
				t.Fatal("the version did not change")
			}
		})
	}
}

func TestAssetManifest_AssetVersion_ChangesWhenAFileIsAddedOrRenamed(t *testing.T) {
	root := assetTree(t)
	before := manifestOf(t, os.DirFS(root)).Version()
	writeFile(t, filepath.Join(root, "js/lib/extra.js"), "")
	afterAdding := manifestOf(t, os.DirFS(root)).Version()
	if err := os.Rename(filepath.Join(root, "js/lib/extra.js"), filepath.Join(root, "js/lib/other.js")); err != nil {
		t.Fatal(err)
	}
	afterRenaming := manifestOf(t, os.DirFS(root)).Version()
	if afterAdding == before || afterRenaming == afterAdding || afterRenaming == before {
		t.Fatalf("versions %s, %s, %s: want three different", before, afterAdding, afterRenaming)
	}
}

var treeFiles = []string{"css/app.css", "css/components/card.css", "js/app.js", "js/lib/http.js"}

func TestAssetManifest_AssetVersion_IgnoresFilesThatAreNotStylesheetsOrScripts(t *testing.T) {
	root := assetTree(t)
	before := manifestOf(t, os.DirFS(root)).Version()
	for name, body := range map[string]string{
		"css/notes.txt":     "not an asset",
		"js/helper.php":     "<?php echo 1;",
		"js/view.blade.php": "<p></p>",
		"js/app.js.map":     "{}",
		// Dotfiles, dot folders and version-control folders are skipped
		// as Finder skips them.
		"js/.hidden.js":       "x",
		"css/.cache/x.css":    "x",
		"js/CVS/x.js":         "x",
		"js/_darcs/x.js":      "x",
		"css/UPPER.CSS":       "x",
		"js/components/x.mjs": "x",
	} {
		writeFile(t, filepath.Join(root, name), body)
	}
	m := manifestOf(t, os.DirFS(root))
	if m.Version() != before {
		t.Fatal("the version changed")
	}
	if got := m.Files(); !slices.Equal(got, treeFiles) {
		t.Fatalf("files %v, want %v", got, treeFiles)
	}
}

func TestAssetManifest_AssetLookup_ResolvesAScannedFileToItsPlaceOnDisk(t *testing.T) {
	root := assetTree(t)
	fsys := os.DirFS(root)
	m := manifestOf(t, fsys)
	for _, c := range []struct{ path, body, contentType string }{
		{"css/components/card.css", `.card { color: red; }`, "text/css; charset=utf-8"},
		{"js/lib/http.js", `export const answer = 42`, "text/javascript; charset=utf-8"},
	} {
		p, ok := m.Lookup(c.path)
		if !ok || p != c.path {
			t.Fatalf("Lookup(%q) = %q, %v", c.path, p, ok)
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil || string(b) != c.body {
			t.Fatalf("%s reads %q, %v", p, b, err)
		}
		if ct := ContentType(c.path); ct != c.contentType {
			t.Fatalf("ContentType(%q) = %q, want %q", c.path, ct, c.contentType)
		}
	}
}

func TestAssetManifest_AssetLookup_ResolvesNothingThatIsNotInTheScannedList(t *testing.T) {
	m := manifestOf(t, os.DirFS(assetTree(t)))
	for _, c := range []struct{ name, path string }{
		{"missing file", "css/missing.css"},
		{"file outside the folders", "secret.txt"},
		{"parent folder", "../secret.txt"},
		{"parent folder from an asset folder", "css/../secret.txt"},
		{"existing asset through a parent folder", "css/../css/app.css"},
		{"leading slash", "/css/app.css"},
		{"backslashes", `css\..\secret.txt`},
		{"backslash as the separator", `css\app.css`},
		{"folder", "css"},
		{"empty path", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if p, ok := m.Lookup(c.path); ok {
				t.Fatalf("Lookup(%q) = %q", c.path, p)
			}
		})
	}
}

func TestAssetManifest_AssetLookup_ListsTheSameFilesWhenAFolderIsGivenWithATrailingSlash(t *testing.T) {
	root := assetTree(t)
	plain := manifestOf(t, os.DirFS(root))
	slashed := manifestOf(t, os.DirFS(root+"/"))
	if !slices.Equal(slashed.Files(), plain.Files()) || slashed.Version() != plain.Version() {
		t.Fatalf("with a trailing slash: %v %s; without: %v %s", slashed.Files(), slashed.Version(), plain.Files(), plain.Version())
	}

	// The same tree one level down, given as a sub-FS of "assets".
	parent := t.TempDir()
	if err := os.Rename(root, filepath.Join(parent, "assets")); err != nil {
		t.Fatal(err)
	}
	sub, err := fs.Sub(os.DirFS(parent), "assets")
	if err != nil {
		t.Fatal(err)
	}
	if m := manifestOf(t, sub); !slices.Equal(m.Files(), plain.Files()) || m.Version() != plain.Version() {
		t.Fatalf("sub-FS: %v %s", m.Files(), m.Version())
	}
}

func TestAssetManifest_AssetLookup_SkipsLinksSoAFileOutsideTheFoldersIsNeverListed(t *testing.T) {
	root := assetTree(t)
	before := manifestOf(t, os.DirFS(root))
	for target, link := range map[string]string{
		"secret.txt":  "js/leak.js",
		"css/app.css": "css/alias.css",
		"js/lib":      "js/linked",
		"missing.js":  "js/broken.js",
	} {
		if err := os.Symlink(filepath.Join(root, target), filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	m := manifestOf(t, os.DirFS(root))
	if !slices.Equal(m.Files(), before.Files()) || m.Version() != before.Version() {
		t.Fatalf("files %v %s, want %v %s", m.Files(), m.Version(), before.Files(), before.Version())
	}
	for _, p := range []string{"js/leak.js", "css/alias.css", "js/linked/http.js"} {
		if _, ok := m.Lookup(p); ok {
			t.Errorf("Lookup(%q) found a link", p)
		}
	}
}

func TestManifest_URL(t *testing.T) {
	m := &Manifest{version: "0123456789abcdef"}
	for in, want := range map[string]string{
		"css/app.css":    "/assets/0123456789abcdef/css/app.css",
		"js/a b.js":      "/assets/0123456789abcdef/js/a%20b.js",
		"js/é.js":        "/assets/0123456789abcdef/js/%C3%A9.js",
		"js/x@y+z~!.js":  "/assets/0123456789abcdef/js/x@y+z~!.js",
		`js/q"<>\^.js`:   "/assets/0123456789abcdef/js/q%22%3C%3E%5C%5E.js",
		"js/percent%.js": "/assets/0123456789abcdef/js/percent%.js",
	} {
		if got := m.URL(in); got != want {
			t.Errorf("URL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestManifest_MissingFolderIsSkipped(t *testing.T) {
	m := manifestOf(t, fstest.MapFS{"css/app.css": {Data: []byte("x")}, "js": {Data: []byte("a file, not a folder")}})
	if got := m.Files(); !slices.Equal(got, []string{"css/app.css"}) {
		t.Fatalf("files %v", got)
	}
	if empty := manifestOf(t, fstest.MapFS{}); len(empty.Files()) != 0 || len(empty.Version()) != 16 {
		t.Fatalf("empty FS: %v %q", empty.Files(), empty.Version())
	}
}

// The manifest over the embedded assets lists the app's entry points.
func TestManifest_EmbeddedEntryPoints(t *testing.T) {
	m := manifestOf(t, assets.FS)
	for _, p := range []string{"css/app.css", "js/app.js"} {
		if got, ok := m.Lookup(p); !ok || got != p {
			t.Errorf("Lookup(%q) = %q, %v", p, got, ok)
		}
	}
}
