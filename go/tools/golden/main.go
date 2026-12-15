// Command golden writes the goldens taken from the PHP app (architecture
// 13.5): php_tests.json from Pest's lister, and one file per generator in
// generators.go from its PHP script. A generator can name a package whose
// `go generate` reads its golden (tables.go of internal/sanitize); that runs
// right after the golden is written.
//
//	go run ./tools/golden                         # every golden, from go/, with the PHP checkout at ../
//	go run ./tools/golden -only=schema.json       # some of them (comma list)
//	go run ./tools/golden -from=FILE              # php_tests.json from a saved `pest --list-tests` output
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
	only := fs.String("only", "", "comma list of golden files to write (default: all)")
	from := fs.String("from", "", "php_tests.json only: read `pest --list-tests` output from this file instead of running Pest")
	out := fs.String("out", "", "php_tests.json only: output file (default: go/testdata/golden/php_tests.json)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	repo, err := repoDir(*repoFlag)
	if err != nil {
		return err
	}
	module, err := harness.ModuleDir()
	if err != nil {
		return err
	}

	selected := splitList(*only)
	if len(selected) == 0 {
		selected = []string{phpTestsFile}
		if *from == "" && *out == "" {
			for _, g := range generators {
				selected = append(selected, g.file)
			}
		}
	}
	for _, file := range selected {
		if file == phpTestsFile {
			if err := writePHPTests(repo, module, *from, *out, stdout); err != nil {
				return err
			}
			continue
		}
		if *from != "" || *out != "" {
			return fmt.Errorf("-from and -out apply to %s only", phpTestsFile)
		}
		g, ok := findGenerator(file)
		if !ok {
			return fmt.Errorf("no generator for %q", file)
		}
		if err := writeGenerated(repo, module, g, stdout); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	return nil
}

func writeGenerated(repo, module string, g generator, stdout io.Writer) error {
	meta, err := newMeta(repo, module, g)
	if err != nil {
		return err
	}
	data, err := runScript(repo, module, g.script)
	if err != nil {
		return err
	}
	b, err := encodeGolden(meta, data)
	if err != nil {
		return err
	}
	path := filepath.Join(goldenDir(module), g.file)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s\n", path)
	if g.generate == "" {
		return nil
	}
	cmd := exec.Command("go", "generate", g.generate)
	cmd.Dir = module
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go generate %s: %v\n%s", g.generate, err, out)
	}
	fmt.Fprintf(stdout, "ran go generate %s\n", g.generate)
	return nil
}

func newMeta(repo, module string, g generator) (Meta, error) {
	php, err := phpMeta()
	if err != nil {
		return Meta{}, err
	}
	files, err := g.sourceFiles(repo, module)
	if err != nil {
		return Meta{}, err
	}
	m := Meta{
		Generator:   "go run ./tools/golden",
		PHPVersion:  php.PHPVersion,
		PCREVersion: php.PCREVersion,
		LCCtype:     php.LCCtype,
	}
	rel, err := filepath.Rel(repo, filepath.Join(module, "tools", "golden", "php", g.script))
	if err != nil {
		return Meta{}, err
	}
	m.Script = filepath.ToSlash(rel)
	if m.Sources, err = hashFiles(repo, files); err != nil {
		return Meta{}, err
	}
	if m.Packages, err = phptests.PackageVersions(repo, g.packages); err != nil {
		return Meta{}, err
	}
	return m, nil
}

func writePHPTests(repo, module, from, out string, stdout io.Writer) error {
	if out == "" {
		out = filepath.Join(module, phptests.GoldenPath)
	}
	var list []byte
	var err error
	if from != "" {
		list, err = os.ReadFile(from)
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
	if err := os.WriteFile(out, b, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %s: %d tests from %d files\n", out, len(golden.Tests), countFiles(golden.Tests))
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
	if err := phptests.CheckPinnedPHP(v[0]); err != nil {
		return phptests.Meta{}, err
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
