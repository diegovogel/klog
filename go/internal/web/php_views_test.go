package web_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// phpResolvesUser is what makes a Blade view or view component ask the
// guard for the user, which reads the remember cookie (SessionGuard::user).
var phpResolvesUser = regexp.MustCompile(`\bauth\(|@auth\b|@guest\b|\bAuth::|request\(\)->user\(|\$request->user\(`)

// TestPHPViews_NoneResolvesTheUser pins the phase-4 finding that no PHP
// template resolves the user (architecture 5.3 and 17): Go reads the
// remember cookie only in the auth, throttle and guest steps, which matches
// PHP only while no template a Public row renders calls auth(). The PHP app
// stays in production until cutover, so a later Blade edit fails here: check
// whether a Public row renders that view, give it the remember-cookie check
// if one does, then narrow this test.
func TestPHPViews_NoneResolvesTheUser(t *testing.T) {
	repo := filepath.Join("..", "..", "..")
	if _, err := os.Stat(filepath.Join(repo, "artisan")); err != nil {
		t.Skip("the PHP tree is gone")
	}
	scanned := 0
	for _, dir := range []string{"resources/views", "app/View"} {
		root := filepath.Join(repo, dir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".php") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			scanned++
			for i, line := range strings.Split(string(b), "\n") {
				if m := phpResolvesUser.FindString(line); m != "" {
					rel, _ := filepath.Rel(repo, path)
					t.Errorf("%s:%d resolves the user (%q)", rel, i+1, m)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scanned == 0 {
		t.Fatal("no PHP view found")
	}
}
