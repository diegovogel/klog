package archtest

import (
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
