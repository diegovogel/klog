package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

// TestGolden_SourcesCurrent fails when a file that decides Pest's list (a
// test file, phpunit.xml, an app class named in a dataset case, Pest's
// version) changed, appeared or went away since php_tests.json was
// written: run `go run ./tools/golden` and update testmap.tsv.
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
