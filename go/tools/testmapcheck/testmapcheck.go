// Package testmapcheck reads go/testmap.tsv and checks it against
// php_tests.json (architecture 13.4). tools/testmap runs it from the command
// line and internal/archtest runs it as TestTestmap_Complete.
package testmapcheck

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

// TSVPath is testmap.tsv, relative to the Go module.
const TSVPath = "testmap.tsv"

// LoadTests reads the PHP tests from php_tests.json.
func LoadTests(mod string) ([]phptests.PHPTest, error) {
	g, err := phptests.Load(filepath.Join(mod, phptests.GoldenPath))
	if err != nil {
		return nil, err
	}
	return g.Tests, nil
}

// CheckModule checks the module's testmap.tsv against its php_tests.json
// and parity/GO_PHASE, and returns the problems found.
func CheckModule(mod string) ([]string, error) {
	tests, err := LoadTests(mod)
	if err != nil {
		return nil, err
	}
	rows, err := ReadTSV(filepath.Join(mod, TSVPath))
	if err != nil {
		return nil, err
	}
	phase, err := harness.GoPhase()
	if err != nil {
		return nil, err
	}
	return Check(rows, tests, phase, mod), nil
}

// Row is one line of testmap.tsv (architecture 13.4).
type Row struct {
	Line               int // in the file, for messages
	File, Describe, It string
	Kind, Target, Note string
}

// Kinds. `pending` rows exist only until the phase in their note ports the
// test; that phase's PR turns them into go, parity or golden rows.
const (
	KindGo      = "go"
	KindParity  = "parity"
	KindGolden  = "golden"
	KindDropped = "dropped"
	KindPending = "pending"
)

const header = "php_file\tdescribe\tit\tkind\ttarget\tnote"

// FirstPortPhase and LastPortPhase bound the plan phases that port tests.
const (
	FirstPortPhase = 3
	LastPortPhase  = harness.LastPhase
)

// Key matches the row to its PHP test, by that test's own key.
func (r Row) Key() string {
	return phptests.PHPTest{File: r.File, Describe: r.Describe, It: r.It}.Key()
}

// GoName is the Go test name for a PHP test (13.4):
// Test<file stem without "Test">_<each describe level>_<it without "it">,
// each part in CamelCase.
func GoName(file, describe, it string) string {
	stem := strings.TrimSuffix(filepath.Base(file), ".php")
	stem = strings.TrimSuffix(stem, "Test")
	parts := []string{camel(stem)}
	if describe != "" {
		for _, d := range strings.Split(describe, phptests.DescribeSep) {
			parts = append(parts, camel(d))
		}
	}
	parts = append(parts, camel(strings.TrimPrefix(it, "it ")))
	return "Test" + strings.Join(parts, "_")
}

// camel joins the words of s, each with its first letter upper-cased.
// Anything that is not a letter or digit separates words, so the result is
// a valid identifier part with no underscores of its own.
func camel(s string) string {
	var b strings.Builder
	upper := true
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			upper = true
			continue
		}
		if upper {
			r = unicode.ToUpper(r)
			upper = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ReadTSV reads testmap.tsv. Lines starting with # are comments.
func ReadTSV(path string) ([]Row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rows []Row
	sc := bufio.NewScanner(f)
	n := 0
	sawHeader := false
	for sc.Scan() {
		n++
		line := sc.Text()
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		if !sawHeader {
			if line != header {
				return nil, fmt.Errorf("%s:%d: the first row must be the header %q", path, n, header)
			}
			sawHeader = true
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 6 {
			return nil, fmt.Errorf("%s:%d: %d columns, want 6", path, n, len(fields))
		}
		rows = append(rows, Row{Line: n, File: fields[0], Describe: fields[1], It: fields[2],
			Kind: fields[3], Target: fields[4], Note: fields[5]})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !sawHeader {
		return nil, fmt.Errorf("%s: no header row", path)
	}
	return rows, nil
}

// Check is the gate. It returns every problem, not only the first.
func Check(rows []Row, tests []phptests.PHPTest, goPhase int, moduleDir string) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	want := map[string]bool{}
	for _, t := range tests {
		want[t.Key()] = true
	}
	seen := map[string]int{}
	names := map[string]string{}
	targets := newTargetIndex(moduleDir)
	for _, r := range rows {
		at := fmt.Sprintf("testmap.tsv:%d", r.Line)
		if prev, ok := seen[r.Key()]; ok {
			add("%s: same test as line %d (%s / %s / %s)", at, prev, r.File, r.Describe, r.It)
			continue
		}
		seen[r.Key()] = r.Line
		if !want[r.Key()] {
			add("%s: no such PHP test in php_tests.json (%s / %s / %s)", at, r.File, r.Describe, r.It)
		}
		name := GoName(r.File, r.Describe, r.It)
		if other, ok := names[name]; ok {
			add("%s: decodes to %s, as does %s", at, name, other)
		}
		names[name] = at

		switch r.Kind {
		case KindGo, KindParity:
			if err := targets.exists(r.Target); err != nil {
				add("%s: %s target %q: %v", at, r.Kind, r.Target, err)
			} else if _, fn, _ := strings.Cut(r.Target, "."); r.Kind == KindGo && fn != name {
				// Parity cases are named for the scenario; a go row is the
				// PHP test's own port and carries its name (13.4).
				add("%s: go target %q must be named %s", at, r.Target, name)
			}
		case KindGolden:
			if err := goldenExists(moduleDir, r.Target); err != nil {
				add("%s: golden target %q: %v", at, r.Target, err)
			}
		case KindDropped:
			if strings.TrimSpace(r.Note) == "" {
				add("%s: dropped without a reason in the note column", at)
			}
		case KindPending:
			phase, err := strconv.Atoi(r.Note)
			switch {
			case err != nil || phase < FirstPortPhase || phase > LastPortPhase:
				add("%s: pending row's note must be its phase, %d to %d; got %q", at, FirstPortPhase, LastPortPhase, r.Note)
			case phase <= goPhase:
				add("%s: still pending, but its phase %d is done (GO_PHASE is %d): port it and give it a go, parity or golden row",
					at, phase, goPhase)
			}
		default:
			add("%s: unknown kind %q", at, r.Kind)
		}
	}
	var missing []string
	for _, t := range tests {
		if _, ok := seen[t.Key()]; !ok {
			missing = append(missing, fmt.Sprintf("%s / %s / %s", t.File, t.Describe, t.It))
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		add("no row for PHP test %s", m)
	}
	return problems
}

var targetRE = regexp.MustCompile(`^([a-z0-9_]+(?:/[a-z0-9_]+)*)\.(Test[A-Za-z0-9_\p{L}]*)$`)

// targetIndex finds test functions by parsing _test.go files, once per
// package folder.
type targetIndex struct {
	module string
	funcs  map[string]map[string]bool
}

func newTargetIndex(module string) *targetIndex {
	return &targetIndex{module: module, funcs: map[string]map[string]bool{}}
}

// exists checks a target of the form <folder under go/>.<TestName>.
func (ix *targetIndex) exists(target string) error {
	m := targetRE.FindStringSubmatch(target)
	if m == nil {
		return fmt.Errorf("want <package folder under go/>.<TestName>")
	}
	dir, name := m[1], m[2]
	funcs, ok := ix.funcs[dir]
	if !ok {
		var err error
		if funcs, err = testFuncs(filepath.Join(ix.module, filepath.FromSlash(dir))); err != nil {
			return err
		}
		ix.funcs[dir] = funcs
	}
	if !funcs[name] {
		return fmt.Errorf("no func %s in %s/*_test.go", name, dir)
	}
	return nil
}

// testFuncs lists the functions `go test` runs as tests in dir: top-level
// func TestX(t *testing.T) in a _test.go file that the build includes.
// TestMain, helpers with other signatures and files excluded by build
// constraints (//go:build ignore) do not count.
func testFuncs(dir string) (map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no test files in %s", dir)
	}
	funcs := map[string]bool{}
	fset := token.NewFileSet()
	for _, path := range files {
		if ok, err := build.Default.MatchFile(dir, filepath.Base(path)); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		testingPkg := testingName(f)
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && testingPkg != "" && isTestName(fn.Name.Name) && takesOnlyT(fn, testingPkg) {
				funcs[fn.Name.Name] = true
			}
		}
	}
	return funcs, nil
}

// testingName is the name the file imports "testing" under, or "".
func testingName(f *ast.File) string {
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == "testing" {
			if imp.Name != nil {
				return imp.Name.Name
			}
			return "testing"
		}
	}
	return ""
}

// isTestName applies go test's rule: "Test" alone, or followed by a rune that
// is not a lower-case letter. go test never runs Testfoo, whatever its type.
func isTestName(name string) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(r)
}

// takesOnlyT reports whether fn is func(name *testing.T) with no results.
func takesOnlyT(fn *ast.FuncDecl, testingPkg string) bool {
	params := fn.Type.Params.List
	if fn.Type.TypeParams != nil || fn.Type.Results != nil || len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "T" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == testingPkg
}

// goldenExists checks a golden target of the form <file under
// testdata/golden/>#<case>. The case is the golden test's own business.
func goldenExists(module, target string) error {
	file, c, ok := strings.Cut(target, "#")
	if !ok || file == "" || c == "" || strings.Contains(file, "..") || filepath.IsAbs(file) {
		return fmt.Errorf("want <file under testdata/golden/>#<case>")
	}
	if _, err := os.Stat(filepath.Join(module, "testdata", "golden", filepath.FromSlash(file))); err != nil {
		return fmt.Errorf("no file testdata/golden/%s", file)
	}
	return nil
}
