// Command golden writes the goldens taken from the PHP app (architecture
// 13.5). Phase 2 has one: testdata/golden/php_tests.json, the list of Pest
// tests that testmap.tsv must account for.
//
//	go run ./tools/golden            # from go/, with the PHP checkout at ../
//	go run ./tools/golden -from=FILE # parse a saved `pest --list-tests` output
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "golden:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("golden", flag.ContinueOnError)
	repoFlag := fs.String("repo", "", "PHP checkout (default: the folder above go/)")
	from := fs.String("from", "", "read `pest --list-tests` output from this file instead of running Pest")
	out := fs.String("out", "", "output file (default: go/testdata/golden/php_tests.json)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	repo, err := repoDir(*repoFlag)
	if err != nil {
		return err
	}
	if *out == "" {
		mod, err := harness.ModuleDir()
		if err != nil {
			return err
		}
		*out = filepath.Join(mod, phptests.GoldenPath)
	}

	var list []byte
	if *from != "" {
		list, err = os.ReadFile(*from)
	} else {
		list, err = pestList(repo)
	}
	if err != nil {
		return err
	}
	golden, err := Build(repo, bytes.NewReader(list))
	if err != nil {
		return err
	}
	b, err := phptests.Encode(golden)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, b, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s: %d tests from %d files\n", *out, len(golden.Tests), countFiles(golden.Tests))
	return nil
}

func repoDir(flagValue string) (string, error) {
	if flagValue != "" {
		return filepath.Abs(flagValue)
	}
	return harness.RepoDir()
}

// pestList runs Pest's own lister. It reads the test files without running
// them: nothing is booted and nothing is written (no result cache).
func pestList(repo string) ([]byte, error) {
	cmd := exec.Command(harness.PHPBin(), "vendor/bin/pest", "--list-tests", "--colors=never", "--do-not-cache-result")
	cmd.Dir = repo
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("pest --list-tests: %v\n%s%s", err, out, stderr.Bytes())
	}
	return out, nil
}

// Build parses the list and adds meta for the checkout it came from.
func Build(repo string, list io.Reader) (phptests.PHPTests, error) {
	tests, err := phptests.ParseListTests(list)
	if err != nil {
		return phptests.PHPTests{}, err
	}
	// Pest lists files in directory order, which differs between systems;
	// tests within a file stay in definition order.
	sort.SliceStable(tests, func(i, j int) bool { return tests[i].File < tests[j].File })
	meta, err := phpMeta()
	if err != nil {
		return phptests.PHPTests{}, err
	}
	meta.Generator = "go run ./tools/golden"
	if meta.Sources, err = phptests.SourceHashes(repo, phptests.DatasetSources(tests)); err != nil {
		return phptests.PHPTests{}, err
	}
	if meta.PestVersion, err = phptests.PestVersion(repo); err != nil {
		return phptests.PHPTests{}, err
	}
	for _, t := range tests {
		if _, ok := meta.Sources[t.File]; !ok {
			return phptests.PHPTests{}, fmt.Errorf("pest listed %s, which is not in the checkout's tests/", t.File)
		}
	}
	return phptests.PHPTests{Meta: meta, Tests: tests}, nil
}

func phpMeta() (phptests.Meta, error) {
	cmd := exec.Command(harness.PHPBin(), "-r", `echo json_encode([PHP_VERSION, PCRE_VERSION, setlocale(LC_CTYPE, 0)]);`)
	out, err := cmd.Output()
	if err != nil {
		return phptests.Meta{}, fmt.Errorf("php: %v", err)
	}
	var v [3]string
	if err := json.Unmarshal(out, &v); err != nil {
		return phptests.Meta{}, fmt.Errorf("php meta %q: %v", out, err)
	}
	return phptests.Meta{PHPVersion: v[0], PCREVersion: v[1], LCCtype: v[2]}, nil
}

func countFiles(tests []phptests.PHPTest) int {
	seen := map[string]bool{}
	for _, t := range tests {
		seen[t.File] = true
	}
	return len(seen)
}
