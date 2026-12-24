package parity

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// pcreRanges is what PCRE's [\p{L}\p{N}] and \s match, as [first, last]
// ranges of code points.
type pcreRanges struct {
	PCRE   string   `json:"pcre"`
	Letter [][2]int `json:"letter_or_number"`
	Space  [][2]int `json:"space"`
}

// Go's search splits words by the letters search_match.json recorded from one
// PCRE (memories' match tables), and the PHP in use may link another: CI's and
// production's are not the development machine's. The same PCRE must take the
// same code points. A newer one knows letters of a newer Unicode, which Go's
// tables do not until the golden is made with it (D154), so those are listed
// (-v shows them), and everything else still fails: a letter the older PCRE has
// and the newer does not, and any difference in \s.
func TestSearch_PCRELettersAsGolden(t *testing.T) {
	harness.GoFrom(t, 7)
	if target, err := harness.Target(); err != nil || target != harness.TargetPHP {
		t.Skip("asks PHP alone, so it runs with -target=php")
	}
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(harness.PHPBin(), filepath.Join(mod, "parity", "testdata", "pcre_letters.php")).Output()
	if err != nil {
		t.Fatalf("pcre_letters.php: %v\n%s", err, out)
	}
	var here pcreRanges
	if err := json.Unmarshal(out, &here); err != nil {
		t.Fatalf("pcre_letters.php: %v\n%.200s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(mod, "testdata", "golden", "search_match.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Meta struct {
			PCRE string `json:"pcre_version"`
		} `json:"meta"`
		Data pcreRanges `json:"data"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	golden.Data.PCRE = golden.Meta.PCRE
	older, newer := golden.Data, here
	if pcreNumber(t, older.PCRE) > pcreNumber(t, newer.PCRE) {
		older, newer = newer, older
	}
	t.Logf("PCRE %s here, the golden's is %s", here.PCRE, golden.Data.PCRE)
	if len(golden.Data.Letter) == 0 || len(golden.Data.Space) == 0 {
		t.Fatal("the golden has no ranges")
	}

	if lost, gained := onlyIn(older.Space, newer.Space), onlyIn(newer.Space, older.Space); lost+gained != "" {
		t.Errorf("\\s differs. Only PCRE %s: %s. Only PCRE %s: %s", older.PCRE, lost, newer.PCRE, gained)
	}
	if lost := onlyIn(older.Letter, newer.Letter); lost != "" {
		t.Errorf("[\\p{L}\\p{N}]: PCRE %s takes these and %s does not: %s", older.PCRE, newer.PCRE, lost)
	}
	if added := onlyIn(newer.Letter, older.Letter); added != "" {
		report := t.Logf
		if pcreNumber(t, older.PCRE) == pcreNumber(t, newer.PCRE) {
			report = t.Errorf
		}
		report("[\\p{L}\\p{N}]: PCRE %s takes these and %s does not: %s", newer.PCRE, older.PCRE, added)
	}
}

// pcreNumber is a PCRE_VERSION such as "10.44 2024-06-07" as 1044.
func pcreNumber(t *testing.T, version string) int {
	t.Helper()
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err != nil {
		t.Fatalf("PCRE version %q: %v", version, err)
	}
	return major*100 + minor
}

// onlyIn lists, as ranges, the code points of a that b does not have.
func onlyIn(a, b [][2]int) string {
	in := make([]bool, 0x110000)
	for _, r := range b {
		for cp := r[0]; cp <= r[1]; cp++ {
			in[cp] = true
		}
	}
	var out []string
	first, last := -1, -1
	flush := func() {
		if first >= 0 {
			out = append(out, fmt.Sprintf("U+%04X..%04X", first, last))
		}
	}
	for _, r := range a {
		for cp := r[0]; cp <= r[1]; cp++ {
			if in[cp] {
				continue
			}
			if first < 0 || cp != last+1 {
				flush()
				first = cp
			}
			last = cp
		}
	}
	flush()
	return strings.Join(out, " ")
}
