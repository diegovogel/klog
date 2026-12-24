package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// passing is a profile every group passes: each gated file has one covered
// block of 100 statements.
func passing() map[string]string {
	blocks := map[string]string{}
	for _, file := range append([]string{
		"internal/auth/a.go",
		"internal/session/a.go",
		"internal/netguard/a.go",
		"internal/sanitize/a.go",
		"internal/importer/a.go",
		"internal/web/a.go",
	}, uploadFiles...) {
		blocks[file+":1.1,2.2"] = "100 1"
	}
	return blocks
}

// gate runs covercheck over a profile of the given blocks, each
// "file:span" to "statements count", plus any lines written as they are.
func gate(t *testing.T, blocks map[string]string, lines ...string) (string, error) {
	t.Helper()
	var b strings.Builder
	b.WriteString("mode: atomic\n")
	for span, rest := range blocks {
		fmt.Fprintf(&b, "%s%s %s\n", module, span, rest)
	}
	for _, line := range lines {
		b.WriteString(line + "\n")
	}
	name := filepath.Join(t.TempDir(), "cover.out")
	if err := os.WriteFile(name, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := run(name, &out)
	return out.String(), err
}

// line is the printed line of one group, its spaces squeezed.
func line(out, group string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, group) {
			return strings.Join(strings.Fields(l), " ")
		}
	}
	return ""
}

func TestCovercheck_PassingProfile(t *testing.T) {
	out, err := gate(t, passing())
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, g := range groups {
		if l := line(out, g.name); !strings.Contains(l, "100.0%") || !strings.HasSuffix(l, " ok") {
			t.Errorf("%s: %q", g.name, l)
		}
	}
	if got, want := line(out, "overall"), "overall 100.0% 1300 of 1300 statements, at least 85.4% ok"; got != want {
		t.Errorf("overall line %q, want %q", got, want)
	}
}

func TestCovercheck_EachGroupHasItsBar(t *testing.T) {
	for _, g := range groups[1:] {
		t.Run(g.name, func(t *testing.T) {
			file := "internal/media/uploads.go"
			if g.dir != "" {
				file = g.dir + "/a.go"
			}
			// A second block of the file, run by no test: 100 of 106
			// statements is 94.3%, 100 of 105 is 95.2%.
			for _, c := range []struct {
				uncovered string
				fails     bool
			}{{"6 0", true}, {"5 0", false}} {
				blocks := passing()
				blocks[file+":3.1,4.2"] = c.uncovered
				// The media group spreads its bar over seven files of
				// 100 statements each.
				if g.files != nil {
					blocks[file+":3.1,4.2"] = map[bool]string{true: "37 0", false: "36 0"}[c.fails]
				}
				out, err := gate(t, blocks)
				if c.fails && (err == nil || err.Error() != "coverage gate failed: "+g.name) {
					t.Errorf("under the bar: error %v\n%s", err, out)
				}
				if !c.fails && err != nil {
					t.Errorf("over the bar: %v\n%s", err, out)
				}
			}
		})
	}
}

// A figure just under the bar fails and never prints as the bar; a figure
// exactly on it passes.
func TestCovercheck_NothingIsRoundedUp(t *testing.T) {
	blocks := passing()
	blocks["internal/auth/a.go:1.1,2.2"] = "94999 1"
	blocks["internal/auth/a.go:3.1,4.2"] = "5001 0"
	out, err := gate(t, blocks)
	if err == nil || !strings.HasPrefix(line(out, "auth"), "auth 94.9% 94999 of 100000 statements") {
		t.Errorf("error %v, line %q", err, line(out, "auth"))
	}
	blocks["internal/auth/a.go:1.1,2.2"] = "95000 1"
	blocks["internal/auth/a.go:3.1,4.2"] = "5000 0"
	if out, err := gate(t, blocks); err != nil {
		t.Errorf("exactly on the bar: %v\n%s", err, out)
	}
}

// -coverpkg writes a package's blocks once for every test binary: a block
// counts once, and is covered when any of them ran it, whichever came first.
func TestCovercheck_RepeatedBlocksAreMerged(t *testing.T) {
	blocks := passing()
	blocks["internal/auth/a.go:1.1,2.2"] = "90 0"
	repeat := module + "internal/auth/a.go:1.1,2.2 90 "
	uncovered := module + "internal/auth/a.go:3.1,4.2 10 0"
	out, err := gate(t, blocks, repeat+"7", repeat+"0", uncovered, uncovered)
	if err == nil || !strings.HasPrefix(line(out, "auth"), "auth 90.0% 90 of 100 statements") {
		t.Errorf("error %v, line %q", err, line(out, "auth"))
	}
}

// The overall figure is its own bar: every gated group can pass while the
// rest of the app is untested. The test support packages are no part of it.
func TestCovercheck_Overall(t *testing.T) {
	blocks := passing()
	blocks["internal/testkit/a.go:1.1,2.2"] = "100000 0"
	blocks["internal/storetest/a.go:1.1,2.2"] = "100000 0"
	out, err := gate(t, blocks)
	if err != nil || !strings.Contains(line(out, "overall"), " 1300 of 1300 ") {
		t.Errorf("the support packages counted: %v, %q", err, line(out, "overall"))
	}
	blocks["internal/web/a.go:3.1,4.2"] = "300 0"
	out, err = gate(t, blocks)
	if err == nil || err.Error() != "coverage gate failed: overall" {
		t.Errorf("error %v\n%s", err, out)
	}
}

// A listed upload file that is gone, and a gated folder with nothing in the
// profile, fail: either would leave the gate measuring less than it says.
func TestCovercheck_NothingLeftToMeasure(t *testing.T) {
	blocks := passing()
	delete(blocks, "internal/media/place.go:1.1,2.2")
	out, err := gate(t, blocks)
	if err == nil || !strings.Contains(line(out, "media uploads"), "FAIL, not in the profile: internal/media/place.go") {
		t.Errorf("a gone file: %v\n%s", err, out)
	}

	blocks = passing()
	delete(blocks, "internal/session/a.go:1.1,2.2")
	out, err = gate(t, blocks)
	if err == nil || !strings.Contains(line(out, "session"), "FAIL, no statements in the profile") {
		t.Errorf("a gone folder: %v\n%s", err, out)
	}
}

// A package under a gated folder is part of it.
func TestCovercheck_FoldersUnderAGroup(t *testing.T) {
	blocks := passing()
	blocks["internal/auth/sub/a.go:1.1,2.2"] = "6 0"
	out, err := gate(t, blocks)
	if err == nil || err.Error() != "coverage gate failed: auth" {
		t.Errorf("error %v\n%s", err, out)
	}
}

// The weekly mutation run takes the upload files this gate does, but sniff.go,
// left out on purpose (architecture 13.1): a list kept by hand in two places.
func TestCovercheck_UploadFilesAreMutated(t *testing.T) {
	b, err := os.ReadFile("../../../.github/workflows/fuzz.yml")
	if err != nil {
		t.Fatal(err)
	}
	mutated := strings.Fields(string(b))
	for _, file := range uploadFiles {
		if got, want := slices.Contains(mutated, "./"+file), file != "internal/media/sniff.go"; got != want {
			t.Errorf("fuzz.yml mutates %s: %v, want %v", file, got, want)
		}
	}
}

// The listed files are the real ones.
func TestCovercheck_UploadFilesExist(t *testing.T) {
	for _, file := range uploadFiles {
		if _, err := os.Stat(filepath.Join("..", "..", file)); err != nil {
			t.Error(err)
		}
	}
}

func TestCovercheck_RefusesWhatIsNoProfile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "cover.out")
	for content, want := range map[string]string{
		"PASS\n":                        "not a coverage profile",
		"mode: set\nx.go:1.1,2.2 1\n":   "line 2",
		"mode: set\nx.go 1 1\n":         "line 2",
		"mode: set\nx.go:1.1,2.2 a 1\n": "line 2",
		"mode: set\nx.go:1.1,2.2 1 a\n": "line 2",
		"":                              "coverage gate failed",
	} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run(name, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want one naming %q", content, err, want)
		}
	}
	if err := run(filepath.Join(t.TempDir(), "gone"), &strings.Builder{}); err == nil {
		t.Error("a missing profile passed")
	}
}
