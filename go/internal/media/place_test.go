package media

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const testUUID = "0f8fad5b-d9cb-469f-a165-70867728950e"

func dataRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := root.MkdirAll("tmp/http/req", 0o700); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

// TestPlace_MovesIntoUploads: media/uploads/YYYY/MM/<uuid>.<ext> in UTC,
// folders 0700 and the file 0600 whatever the spool's mode, the bytes moved
// and the spooled name gone.
func TestPlace_MovesIntoUploads(t *testing.T) {
	root, dir := dataRoot(t)
	if err := root.WriteFile("tmp/http/req/0.part", []byte("photo bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 22:00 on 31 January in New York is 1 February in UTC.
	ny := time.FixedZone("EST", -5*3600)
	path, err := Place(root, "tmp/http/req/0.part", time.Date(2026, 1, 31, 22, 0, 0, 0, ny), testUUID, "jpg")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^uploads/\d{4}/\d{2}/[0-9a-f-]{36}\.jpg$`).MatchString(path) || path != "uploads/2026/02/"+testUUID+".jpg" {
		t.Fatalf("path = %q", path)
	}
	got, err := root.ReadFile("media/" + path)
	if err != nil || string(got) != "photo bytes" {
		t.Fatalf("placed file: %q, %v", got, err)
	}
	if _, err := root.Lstat("tmp/http/req/0.part"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the spooled file is still there: %v", err)
	}
	for _, d := range []string{"media", "media/uploads", "media/uploads/2026", "media/uploads/2026/02"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || fi.Mode().Perm() != 0o700 || !fi.IsDir() {
			t.Errorf("%s: %v, %v", d, fi.Mode(), err)
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "media", path)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("placed file mode %v, %v", fi.Mode(), err)
	}

	// A second file the same month goes beside it; the same name is refused,
	// never overwritten.
	if err := root.WriteFile("tmp/http/req/1.part", []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Place(root, "tmp/http/req/1.part", time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC), testUUID, "jpg"); err == nil {
		t.Fatal("placing over an existing file: want an error")
	}
	if got, _ := root.ReadFile("media/" + path); string(got) != "photo bytes" {
		t.Fatalf("the existing file changed: %q", got)
	}
	if _, err := root.Lstat("tmp/http/req/1.part"); err != nil {
		t.Fatalf("a refused spool must stay where it is: %v", err)
	}
}

// TestPlace_RefusesEscapes: the spooled path must be a regular file inside
// the data folder (no "..", no absolute path, no symlink), and the name
// parts must be a lowercase UUID and an alphanumeric extension.
func TestPlace_RefusesEscapes(t *testing.T) {
	root, dir := dataRoot(t)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("tmp/http/req/real.part", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("klog.sqlite", []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.part", filepath.Join(dir, "tmp/http/req/link.part")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "tmp/http/req/out.part")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "tmp/escape")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct{ name, spooled, id, ext string }{
		{"parent", "../secret", testUUID, "jpg"},
		{"parent inside", "tmp/../../secret", testUUID, "jpg"},
		{"absolute", outside, testUUID, "jpg"},
		{"backslash", `tmp\http\req\real.part`, testUUID, "jpg"},
		{"empty", "", testUUID, "jpg"},
		{"symlink inside", "tmp/http/req/link.part", testUUID, "jpg"},
		{"symlink outside", "tmp/http/req/out.part", testUUID, "jpg"},
		{"through a symlinked folder", "tmp/escape/secret", testUUID, "jpg"},
		{"a folder", "tmp/http/req", testUUID, "jpg"},
		{"outside tmp", "klog.sqlite", testUUID, "jpg"},
		{"missing", "tmp/http/req/none.part", testUUID, "jpg"},
		{"uppercase uuid", "tmp/http/req/real.part", strings.ToUpper(testUUID), "jpg"},
		{"uuid with a slash", "tmp/http/req/real.part", "../../../../../../../../../../tmp/x", "jpg"},
		{"short uuid", "tmp/http/req/real.part", testUUID[:35], "jpg"},
		{"empty extension", "tmp/http/req/real.part", testUUID, ""},
		{"extension with a slash", "tmp/http/req/real.part", testUUID, "x/../../y"},
		{"extension with a dot", "tmp/http/req/real.part", testUUID, "php.jpg"},
		{"extension with a nul", "tmp/http/req/real.part", testUUID, "jpg\x00"},
	} {
		if path, err := Place(root, c.spooled, now, c.id, c.ext); err == nil {
			t.Errorf("%s: Place gave %q, want an error", c.name, path)
		}
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "outside" {
		t.Fatalf("the file outside the data folder: %q, %v", b, err)
	}
	if b, err := root.ReadFile("tmp/http/req/real.part"); err != nil || string(b) != "x" {
		t.Fatalf("the real spool: %q, %v", b, err)
	}
	if b, err := root.ReadFile("klog.sqlite"); err != nil || string(b) != "db" {
		t.Fatalf("the database: %q, %v", b, err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "media", "uploads", "2026", "01"))
	if len(entries) != 0 {
		t.Fatalf("refused placements left files: %v", entries)
	}
}

// TestSyncFolders_OncePerFolder: placing three files syncs nothing, and
// SyncFolders then syncs their one month folder once (it was once per
// file); a sync failure is returned.
func TestSyncFolders_OncePerFolder(t *testing.T) {
	root, _ := dataRoot(t)
	var synced []string
	syncFolder = func(_ *os.Root, dir string) error {
		synced = append(synced, dir)
		return nil
	}
	t.Cleanup(func() { syncFolder = syncDir })
	var paths []string
	for i, id := range []string{testUUID, "11111111-2222-4333-8444-555555555555", "66666666-7777-4888-9999-aaaaaaaaaaaa"} {
		name := fmt.Sprintf("tmp/http/req/%d.part", i)
		if err := root.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		path, err := Place(root, name, time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), id, "png")
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	if err := SyncFolders(root, paths); err != nil {
		t.Fatal(err)
	}
	if want := []string{"media/uploads/2026/01"}; !slices.Equal(synced, want) {
		t.Errorf("synced %q, want %q", synced, want)
	}
	syncFolder = func(*os.Root, string) error { return errors.New("sync failed") }
	if err := SyncFolders(root, paths); err == nil {
		t.Error("a failed sync was not returned")
	}
}

// TestRemove: the file goes, a missing one is not an error, and a path out
// of the media folder is refused.
func TestRemove(t *testing.T) {
	root, dir := dataRoot(t)
	if err := root.WriteFile("tmp/http/req/0.part", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := Place(root, "tmp/http/req/0.part", time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC), testUUID, "png")
	if err != nil {
		t.Fatal(err)
	}
	if err := Remove(root, path); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat("media/" + path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("still there: %v", err)
	}
	if err := Remove(root, path); err != nil {
		t.Fatalf("removing a missing file: %v", err)
	}
	if err := root.WriteFile("tmp/keep", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"../tmp/keep", filepath.Join(dir, "tmp", "keep"), "", `..\tmp\keep`} {
		if err := Remove(root, p); err == nil {
			t.Errorf("Remove(%q): want an error", p)
		}
	}
	if _, err := root.Lstat("tmp/keep"); err != nil {
		t.Fatalf("a refused Remove deleted a file: %v", err)
	}
}
