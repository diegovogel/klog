// Package phptests reads Pest's test list and php_tests.json, shared by
// tools/golden (which writes it) and tools/testmap (which checks against it).
package phptests

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// PHPTests is testdata/golden/php_tests.json: one entry per Pest `it` or
// `test`, dataset cases collapsed (architecture 13.4).
type PHPTests struct {
	Meta  Meta      `json:"meta"`
	Tests []PHPTest `json:"tests"`
}

// Meta records what the golden was generated from, so TestGolden_SourcesCurrent
// can tell when it is stale.
// PinnedPHP is the PHP minor version every golden comes from: production's
// (read from the server on 2026-12-15). Another minor version can change
// what the goldens record (PHP 8.6 changes trim(), and each minor version
// ships its own Unicode tables for mb_strtolower), so the generator refuses
// it and TestGolden_PinnedPHP checks every committed golden.
const PinnedPHP = "8.5"

// CheckPinnedPHP refuses a PHP_VERSION outside PinnedPHP.
func CheckPinnedPHP(version string) error {
	if !strings.HasPrefix(version, PinnedPHP+".") {
		return fmt.Errorf("PHP %s: the goldens come from PHP %s, production's version; set KLOG_PHP_BIN to a PHP %s binary", version, PinnedPHP, PinnedPHP)
	}
	return nil
}

type Meta struct {
	Generator   string            `json:"generator"`
	PHPVersion  string            `json:"php_version"`
	PCREVersion string            `json:"pcre_version"`
	LCCtype     string            `json:"lc_ctype"`
	PestVersion string            `json:"pest_version"` // from composer.lock
	Sources     map[string]string `json:"sources"`      // path relative to the repository -> SHA-256
}

// PHPTest is one Pest test as Pest names it, decoded.
type PHPTest struct {
	File     string   `json:"file"`               // tests/Feature/ChunkedUploadTest.php
	Describe string   `json:"describe"`           // describe levels joined with " → ", "" for none
	It       string   `json:"it"`                 // "it rejects ..." or a test() description
	Datasets []string `json:"datasets,omitempty"` // dataset case names, in Pest's order
}

// Key identifies a test across php_tests.json and testmap.tsv.
func (p PHPTest) Key() string { return p.File + "\t" + p.Describe + "\t" + p.It }

// DescribeSep joins nested describe levels.
const DescribeSep = " → "

var listLineRE = regexp.MustCompile(`^ - P\\(\S+?)::__pest_evaluable_(.*)$`)

// ParseListTests reads `pest --list-tests` output. Pest prints each test as
// P\Tests\Feature\ChunkedUploadTest::__pest_evaluable__chunked_upload__→__init__→_it_rejects_...,
// optionally followed by a dataset suffix in double quotes.
func ParseListTests(r io.Reader) ([]PHPTest, error) {
	type group struct {
		test        PHPTest
		withDataset bool
		plain       int
	}
	var order []string
	groups := map[string]*group{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	lines := 0
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), " \r")
		if !strings.HasPrefix(line, " - ") {
			continue
		}
		// Pest ends its list with a "." on the last line. No line can end
		// in one otherwise: an evaluable name has no "." and a dataset
		// suffix ends in a quote.
		line = strings.TrimSuffix(line, ".")
		m := listLineRE.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("unrecognised test line %q", line)
		}
		lines++
		t, dataset, err := decode(m[1], m[2])
		if err != nil {
			return nil, fmt.Errorf("%q: %w", line, err)
		}
		g, ok := groups[t.Key()]
		if !ok {
			g = &group{test: t}
			groups[t.Key()] = g
			order = append(order, t.Key())
		}
		if dataset == "" {
			g.plain++
		} else {
			g.withDataset = true
			g.test.Datasets = append(g.test.Datasets, dataset)
		}
		if g.plain > 1 || (g.plain > 0 && g.withDataset) {
			return nil, fmt.Errorf("two tests decode to %s / %q / %q", t.File, t.Describe, t.It)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if lines == 0 {
		return nil, fmt.Errorf("no tests in the output")
	}
	out := make([]PHPTest, 0, len(order))
	for _, k := range order {
		out = append(out, groups[k].test)
	}
	return out, nil
}

// decode applies Pest's Str::evaluable backwards: drop the dataset suffix,
// split describe levels on "_→_", strip the "_" each backtick left at both
// ends of a describe level, and read "__" as "_" and a single "_" as a space.
func decode(class, method string) (PHPTest, string, error) {
	parts := strings.Split(class, `\`)
	if len(parts) < 2 || parts[0] != "Tests" {
		return PHPTest{}, "", fmt.Errorf("class %q is not under Tests", class)
	}
	file := "tests/" + strings.Join(parts[1:], "/") + ".php"

	dataset := ""
	if i := strings.IndexByte(method, '"'); i >= 0 {
		suffix := method[i:]
		method = method[:i]
		if len(suffix) < 2 || !strings.HasSuffix(suffix, `"`) {
			return PHPTest{}, "", fmt.Errorf("malformed dataset suffix %q", suffix)
		}
		dataset = suffix[1 : len(suffix)-1]
		if strings.HasPrefix(dataset, `dataset "`) && strings.HasSuffix(dataset, `"`) {
			dataset = dataset[len(`dataset "`) : len(dataset)-1]
		}
	}
	// Str::evaluable leaves only these bytes, so anything else is not part
	// of the name and would end up in a key.
	for i := 0; i < len(method); i++ {
		if c := method[i]; !(c == '_' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return PHPTest{}, "", fmt.Errorf("byte %q cannot be in an evaluable name", c)
		}
	}
	levels := strings.Split(method, "_→_")
	var describes []string
	for _, d := range levels[:len(levels)-1] {
		if len(d) < 2 || d[0] != '_' || d[len(d)-1] != '_' {
			return PHPTest{}, "", fmt.Errorf("describe level %q lacks its backtick underscores", d)
		}
		describes = append(describes, unevaluable(d[1:len(d)-1]))
	}
	it := unevaluable(levels[len(levels)-1])
	if strings.TrimSpace(it) == "" {
		return PHPTest{}, "", fmt.Errorf("empty test description")
	}
	return PHPTest{File: file, Describe: strings.Join(describes, DescribeSep), It: it}, dataset, nil
}

func unevaluable(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '_' {
			if i+1 < len(s) && s[i+1] == '_' {
				b.WriteByte('_')
				i++
			} else {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// SourceHashes is SHA-256 of every file that decides the list Pest prints:
// each PHP file under tests/ (the tests and what they load: Pest.php,
// TestCase.php, datasets), phpunit.xml (which folders are listed), and the
// app files named in appFiles, whose values become dataset case names (see
// DatasetSources). Pest's own version is Meta.PestVersion.
func SourceHashes(repo string, appFiles []string) (map[string]string, error) {
	out := map[string]string{}
	add := func(path string) error {
		sum, err := HashFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(repo, path)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = sum
		return nil
	}
	err := filepath.WalkDir(filepath.Join(repo, "tests"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".php") {
			return nil
		}
		return add(path)
	})
	if err != nil {
		return nil, err
	}
	for _, f := range append([]string{"phpunit.xml"}, appFiles...) {
		if err := add(filepath.Join(repo, filepath.FromSlash(f))); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// appClassRE finds an app class in a dataset case name: Pest names a case
// that holds an object after its class, e.g. `(App\Enums\MimeType Enum
// (JPEG, 'image/jpeg'))` for `->with(MimeType::cases())`.
var appClassRE = regexp.MustCompile(`\bApp((?:\\[A-Za-z_][A-Za-z0-9_]*)+)`)

// DatasetSources lists the app files (app/...) whose classes appear in
// dataset case names, so a change to them (a new enum case) makes the
// golden stale too.
func DatasetSources(tests []PHPTest) []string {
	seen := map[string]bool{}
	for _, t := range tests {
		for _, d := range t.Datasets {
			for _, m := range appClassRE.FindAllStringSubmatch(d, -1) {
				seen["app"+strings.ReplaceAll(m[1], `\`, "/")+".php"] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// AppSources is the app/ part of a recorded Sources map, to recompute it.
func AppSources(sources map[string]string) []string {
	var out []string
	for f := range sources {
		if strings.HasPrefix(f, "app/") {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// PestVersion is the pestphp/pest version in composer.lock. Pest's own code
// (Str::evaluable, the list format) decides how names are printed.
func PestVersion(repo string) (string, error) {
	v, err := PackageVersions(repo, []string{"pestphp/pest"})
	if err != nil {
		return "", err
	}
	return v["pestphp/pest"], nil
}

// PackageVersions are the composer.lock versions of the named packages; a
// name the lock lacks is an error.
func PackageVersions(repo string, names []string) (map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(repo, "composer.lock"))
	if err != nil {
		return nil, err
	}
	var lock struct {
		Packages    []struct{ Name, Version string } `json:"packages"`
		PackagesDev []struct{ Name, Version string } `json:"packages-dev"`
	}
	if err := json.Unmarshal(b, &lock); err != nil {
		return nil, fmt.Errorf("composer.lock: %v", err)
	}
	out := map[string]string{}
	for _, p := range append(lock.Packages, lock.PackagesDev...) {
		if slices.Contains(names, p.Name) {
			out[p.Name] = p.Version
		}
	}
	for _, n := range names {
		if _, ok := out[n]; !ok {
			return nil, fmt.Errorf("composer.lock has no %s", n)
		}
	}
	return out, nil
}

// HashFile is the hex SHA-256 of a file's contents.
func HashFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// DiffSources lists the files whose hash differs, appeared or disappeared.
func DiffSources(recorded, current map[string]string) []string {
	var diff []string
	for path, sum := range current {
		if old, ok := recorded[path]; !ok {
			diff = append(diff, "added "+path)
		} else if old != sum {
			diff = append(diff, "changed "+path)
		}
	}
	for path := range recorded {
		if _, ok := current[path]; !ok {
			diff = append(diff, "removed "+path)
		}
	}
	slices.Sort(diff)
	return diff
}

// GoldenPath is php_tests.json, relative to the Go module.
const GoldenPath = "testdata/golden/php_tests.json"

// Encode is the file format: indented, one trailing newline.
func Encode(g PHPTests) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(g); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Load reads php_tests.json.
func Load(path string) (PHPTests, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return PHPTests{}, err
	}
	var g PHPTests
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return PHPTests{}, fmt.Errorf("%s: %v", path, err)
	}
	return g, nil
}

// PHPTreePresent reports whether the PHP app is still beside the Go module:
// after cutover it is gone and the goldens are fixed data.
func PHPTreePresent(repo string) bool {
	for _, p := range []string{"artisan", "tests/Pest.php"} {
		if _, err := os.Stat(filepath.Join(repo, p)); err != nil {
			return false
		}
	}
	return true
}
