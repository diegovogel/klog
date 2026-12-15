package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

// TestGolden_SourcesCurrent fails when a file that decides a golden changed,
// appeared or went away since the golden was written, or a Composer package
// it depends on moved: run `go run ./tools/golden` (and, for php_tests.json,
// update testmap.tsv). For php_tests.json those files are the test files,
// phpunit.xml, the app classes named in dataset cases and Pest's version;
// for the others, each generator's row in generators.go.
func TestGolden_SourcesCurrent(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	repo, err := harness.RepoDir()
	if err != nil {
		t.Fatal(err)
	}
	if !phptests.PHPTreePresent(repo) {
		t.Skip("the PHP tree is gone; the goldens are fixed data")
	}
	t.Run(phpTestsFile, func(t *testing.T) { phpTestsCurrent(t, mod, repo) })
	for _, g := range generators {
		t.Run(g.file, func(t *testing.T) {
			golden, err := loadGolden(filepath.Join(goldenDir(mod), g.file))
			if err != nil {
				t.Fatal(err)
			}
			diff, err := g.staleness(repo, mod, golden.Meta)
			if err != nil {
				t.Fatal(err)
			}
			if len(diff) > 0 {
				t.Fatalf("%s is stale; run `go run ./tools/golden -only=%s` from go/:\n  %s", g.file, g.file, strings.Join(diff, "\n  "))
			}
		})
	}
}

func phpTestsCurrent(t *testing.T, mod, repo string) {
	golden, err := phptests.Load(filepath.Join(mod, phptests.GoldenPath))
	if err != nil {
		t.Fatal(err)
	}
	current, err := phptests.SourceHashes(repo, phptests.AppSources(golden.Meta.Sources))
	if err != nil {
		t.Fatal(err)
	}
	diff := phptests.DiffSources(golden.Meta.Sources, current)
	pest, err := phptests.PestVersion(repo)
	if err != nil {
		t.Fatal(err)
	}
	if pest != golden.Meta.PestVersion {
		diff = append(diff, fmt.Sprintf("pestphp/pest is %s in composer.lock, the golden was written with %s", pest, golden.Meta.PestVersion))
	}
	if len(diff) > 0 {
		t.Fatalf("php_tests.json is stale; run `go run ./tools/golden` from go/ and update testmap.tsv:\n  %s",
			strings.Join(diff, "\n  "))
	}
}

// TestGolden_PinnedPHP fails when a golden was written by another PHP minor
// version than production's (Codex review: the staleness check compared
// only sources and packages, so a regeneration after a PHP upgrade passed).
// It reads only the committed metadata, so it runs without PHP.
func TestGolden_PinnedPHP(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	tests, err := phptests.Load(filepath.Join(mod, phptests.GoldenPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := phptests.CheckPinnedPHP(tests.Meta.PHPVersion); err != nil {
		t.Errorf("%s: %v", phpTestsFile, err)
	}
	for _, g := range generators {
		golden, err := loadGolden(filepath.Join(goldenDir(mod), g.file))
		if err != nil {
			t.Fatal(err)
		}
		if err := phptests.CheckPinnedPHP(golden.Meta.PHPVersion); err != nil {
			t.Errorf("%s: %v", g.file, err)
		}
	}
}
