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
	if err := root.MkdirAll("tmp/1/http/req", 0o700); err != nil {
		t.Fatal(err)
	}
	return root, dir
}

// TestPlace_MovesIntoUploads: media/uploads/YYYY/MM/<uuid>.<ext> in UTC,
// folders 0700 and the file 0600 whatever the spool's mode, the bytes moved
// and the spooled name gone.
func TestPlace_MovesIntoUploads(t *testing.T) {
	root, dir := dataRoot(t)
	if err := root.WriteFile("tmp/1/http/req/0.part", []byte("photo bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 22:00 on 31 January in New York is 1 February in UTC.
	ny := time.FixedZone("EST", -5*3600)
	path, err := Place(root, "tmp/1/http/req/0.part", time.Date(2026, 1, 31, 22, 0, 0, 0, ny), testUUID, "jpg")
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
	if _, err := root.Lstat("tmp/1/http/req/0.part"); !errors.Is(err, fs.ErrNotExist) {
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
	if err := root.WriteFile("tmp/1/http/req/1.part", []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Place(root, "tmp/1/http/req/1.part", time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC), testUUID, "jpg"); err == nil {
		t.Fatal("placing over an existing file: want an error")
	}
	if got, _ := root.ReadFile("media/" + path); string(got) != "photo bytes" {
		t.Fatalf("the existing file changed: %q", got)
	}
	if _, err := root.Lstat("tmp/1/http/req/1.part"); err != nil {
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
	if err := root.WriteFile("tmp/1/http/req/real.part", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("klog.sqlite", []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.part", filepath.Join(dir, "tmp/1/http/req/link.part")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "tmp/1/http/req/out.part")); err != nil {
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
		{"symlink inside", "tmp/1/http/req/link.part", testUUID, "jpg"},
		{"symlink outside", "tmp/1/http/req/out.part", testUUID, "jpg"},
		{"through a symlinked folder", "tmp/escape/secret", testUUID, "jpg"},
		{"a folder", "tmp/1/http/req", testUUID, "jpg"},
		{"outside tmp", "klog.sqlite", testUUID, "jpg"},
		{"missing", "tmp/1/http/req/none.part", testUUID, "jpg"},
		{"uppercase uuid", "tmp/1/http/req/real.part", strings.ToUpper(testUUID), "jpg"},
		{"uuid with a slash", "tmp/1/http/req/real.part", "../../../../../../../../../../tmp/x", "jpg"},
		{"short uuid", "tmp/1/http/req/real.part", testUUID[:35], "jpg"},
		{"empty extension", "tmp/1/http/req/real.part", testUUID, ""},
		{"extension with a slash", "tmp/1/http/req/real.part", testUUID, "x/../../y"},
		{"extension with a dot", "tmp/1/http/req/real.part", testUUID, "php.jpg"},
		{"extension with a nul", "tmp/1/http/req/real.part", testUUID, "jpg\x00"},
	} {
		if path, err := Place(root, c.spooled, now, c.id, c.ext); err == nil {
			t.Errorf("%s: Place gave %q, want an error", c.name, path)
		}
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "outside" {
		t.Fatalf("the file outside the data folder: %q, %v", b, err)
	}
	if b, err := root.ReadFile("tmp/1/http/req/real.part"); err != nil || string(b) != "x" {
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
	t.Cleanup(func() { syncFolder = syncPath })
	var paths []string
	for i, id := range []string{testUUID, "11111111-2222-4333-8444-555555555555", "66666666-7777-4888-9999-aaaaaaaaaaaa"} {
		name := fmt.Sprintf("tmp/1/http/req/%d.part", i)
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

// TestPlace_MailsNoFileName: a destination that cannot be looked at is the
// same error mail for every upload, so that one cause is one mail.
func TestPlace_MailsNoFileName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permissions do not stop root")
	}
	root, _ := dataRoot(t)
	if err := root.WriteFile("tmp/1/http/req/0.part", []byte("photo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.MkdirAll("media/uploads/2026/02", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod("media/uploads/2026/02", 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Chmod("media/uploads/2026/02", 0o700) })
	_, err := Place(root, "tmp/1/http/req/0.part", time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC), testUUID, "jpg")
	var mailed interface{ Mailed() string }
	if !errors.As(err, &mailed) || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("error: %v", err)
	}
	if !strings.Contains(err.Error(), testUUID) || strings.Contains(mailed.Mailed(), testUUID) {
		t.Errorf("error %v, mailed %q", err, mailed.Mailed())
	}
}

// Every step that can fail says so, and no path is returned.
func TestPlace_ReturnsItsFailures(t *testing.T) {
	now := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	try := func(t *testing.T, break_ func(t *testing.T, root *os.Root)) {
		t.Helper()
		root, _ := dataRoot(t)
		if err := root.WriteFile("tmp/1/http/req/0.part", []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		break_(t, root)
		if path, err := Place(root, "tmp/1/http/req/0.part", now, testUUID, "png"); err == nil || path != "" {
			t.Errorf("path %q, error %v", path, err)
		}
	}
	t.Run("no upload folder", func(t *testing.T) {
		try(t, func(t *testing.T, root *os.Root) {
			if err := root.RemoveAll("media"); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile("media", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("no rename", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permissions do not stop root")
		}
		try(t, func(t *testing.T, root *os.Root) {
			if err := root.MkdirAll("media/uploads/2026/01", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := root.Chmod("media/uploads/2026/01", 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = root.Chmod("media/uploads/2026/01", 0o700) })
		})
	})
}

func TestSyncFolders_MissingFolder(t *testing.T) {
	root, _ := dataRoot(t)
	if err := SyncFolders(root, []string{"uploads/2026/01/a.png"}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a folder that is not there: %v", err)
	}
}

// What may become part of a path.
func TestNames_InPaths(t *testing.T) {
	for ext, want := range map[string]bool{
		"0": true, "9": true, "a": true, "z": true, "A": true, "Z": true, "jpg": true, strings.Repeat("a", 16): true,
		"": false, strings.Repeat("a", 17): false, "a.b": false, "a/b": false, "/": false, ":": false, "@": false,
		"[": false, "`": false, "{": false, "é": false,
	} {
		if isExtension(ext) != want {
			t.Errorf("isExtension(%q) != %v", ext, want)
		}
	}
	for _, c := range []struct {
		id    string
		uuid  bool
		route bool
	}{
		{testUUID, true, true}, {strings.ToUpper(testUUID), false, true},
		{strings.Repeat("a", 36), false, false}, {strings.Replace(testUUID, "-", "a", 1), false, false},
		{"../" + testUUID[3:], false, false}, {testUUID + "a", false, false}, {testUUID[:35], false, false}, {"", false, false},
	} {
		if isUUID(c.id) != c.uuid || sessionID(c.id) != c.route {
			t.Errorf("%q: isUUID %v, sessionID %v", c.id, isUUID(c.id), sessionID(c.id))
		}
	}
}
