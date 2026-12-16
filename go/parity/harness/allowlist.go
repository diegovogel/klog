package harness

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// AllowlistRow is one row of parity/allowlist.tsv.
type AllowlistRow struct {
	Kind   string // "normalization" or "race"
	ID     string
	Reason string
}

// ReadAllowlist parses an allowlist file: tab-separated kind, id and reason,
// with blank lines and lines starting with "#" ignored. It refuses an
// unknown kind, a duplicate id and a row without a reason.
func ReadAllowlist(path string) (map[string]AllowlistRow, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rows := map[string]AllowlistRow{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s:%d: want kind, id and reason separated by tabs", path, n)
		}
		row := AllowlistRow{Kind: fields[0], ID: fields[1], Reason: strings.TrimSpace(fields[2])}
		if row.Kind != "normalization" && row.Kind != "race" {
			return nil, fmt.Errorf("%s:%d: kind %q: want normalization or race", path, n, row.Kind)
		}
		if row.ID == "" || row.Reason == "" {
			return nil, fmt.Errorf("%s:%d: a row needs an id and a reason", path, n)
		}
		if _, dup := rows[row.ID]; dup {
			return nil, fmt.Errorf("%s:%d: id %q appears twice", path, n, row.ID)
		}
		rows[row.ID] = row
	}
	return rows, sc.Err()
}

// Allowlisted returns the row with this id from parity/allowlist.tsv, and
// fails the test when there is none, so a test can only lean on a reviewed
// row.
func Allowlisted(t testing.TB, id string) AllowlistRow {
	t.Helper()
	mod, err := ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ReadAllowlist(filepath.Join(mod, "parity", "allowlist.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	row, ok := rows[id]
	if !ok {
		t.Fatalf("parity/allowlist.tsv has no row %q", id)
	}
	return row
}

// SkipAllowlisted skips a case that the row id says neither app is asked to
// answer, such as a request a proxy answers in front of both (D36).
func SkipAllowlisted(t testing.TB, id string) {
	t.Helper()
	row := Allowlisted(t, id)
	t.Skipf("parity/allowlist.tsv %s (%s): %s", row.ID, row.Kind, row.Reason)
}
