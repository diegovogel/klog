package archtest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/testmapcheck"
)

// TestTestmap_Complete is the gate (architecture 13.4): exactly one row per
// php_tests.json entry, every go and parity target exists, no dropped row
// without a reason, no pending row for a finished phase.
func TestTestmap_Complete(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	problems, err := testmapcheck.CheckModule(mod)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("testmap.tsv (%d problems):\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// Every name architecture 13.6 lists is a test, a fuzz target or a case of
// storetest's suite; a name ending in * is a prefix.
func TestRequiredTests_Exist(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(moduleRoot, "..", "docs", "plans", "go-port-architecture.md"))
	_, list, _ := strings.Cut(string(doc), "\n### 13.6 ")
	list, _, _ = strings.Cut(list, "\n### ")
	paths, _ := filepath.Glob(filepath.Join(moduleRoot, "internal/storetest/storetest.go"))
	for _, depth := range []string{"*", "*/*", "*/*/*"} {
		found, _ := filepath.Glob(filepath.Join(moduleRoot, depth, "*_test.go"))
		paths = append(paths, found...)
	}
	code := ""
	for _, p := range paths {
		src, _ := os.ReadFile(p)
		code += string(src)
	}
	names := regexp.MustCompile("`((?:Test|Fuzz)[A-Za-z0-9_]*)(\\*?)`").FindAllStringSubmatch(list, -1)
	if err != nil || len(names) < 50 {
		t.Fatalf("read %d names from 13.6: %v", len(names), err)
	}
	for _, m := range names {
		end := map[string]string{"": `\b`}[m[2]]
		if !regexp.MustCompile(`(?m)^(func |\t\{")` + m[1] + end).MatchString(code) {
			t.Errorf("13.6 names %s%s, which no test is called", m[1], m[2])
		}
	}
}
