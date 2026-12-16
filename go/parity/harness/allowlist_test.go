package harness

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var dNumberRE = regexp.MustCompile(`\bD(\d+)\b`)

// The suite's allowlist parses, and every race row cites one of the race
// rows of the register (architecture 0: D18 to D20, D35, D37).
func TestAllowlist_File(t *testing.T) {
	mod, err := ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ReadAllowlist(filepath.Join(mod, "parity", "allowlist.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows["percent-escape-malformed"]; !ok {
		t.Error("the D36 row is missing")
	}
	races := map[string]bool{"18": true, "19": true, "20": true, "35": true, "37": true}
	for _, row := range rows {
		if row.Kind != "race" {
			continue
		}
		ok := false
		for _, m := range dNumberRE.FindAllStringSubmatch(row.Reason, -1) {
			ok = ok || races[m[1]]
		}
		if !ok {
			t.Errorf("race row %s cites none of D18, D19, D20, D35, D37", row.ID)
		}
	}
}

func TestAllowlist_Refuses(t *testing.T) {
	for name, content := range map[string]string{
		"unknown kind": "behavior\tx\tbecause\n",
		"no reason":    "normalization\tx\t \n",
		"two fields":   "normalization\tx\n",
		"duplicate id": "normalization\tx\ta\nrace\tx\tD18\n",
	} {
		path := filepath.Join(t.TempDir(), "allowlist.tsv")
		if err := os.WriteFile(path, []byte("# kind\tid\treason\n"+content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadAllowlist(path); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// down and up take only the arguments Instance.Maintenance passes: a
// --secret, --render or --redirect would change what a 503 looks like.
func TestCommand_MaintenanceArguments(t *testing.T) {
	for _, ok := range [][]string{{"down", "--retry=5"}, {"up"}} {
		if err := checkCommand(ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	for _, refused := range [][]string{{"down"}, {"down", "--retry=60"}, {"down", "--retry=5", "--secret=x"},
		{"down", "--render=errors::503"}, {"up", "--force"}} {
		if err := checkCommand(refused); err == nil {
			t.Errorf("%v was allowed", refused)
		}
	}
}
