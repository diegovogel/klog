package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

// TestTestmap_Complete is the gate (architecture 13.4): exactly one row per
// php_tests.json entry, every go and parity target exists, no dropped row
// without a reason, no pending row for a finished phase.
func TestTestmap_Complete(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	problems, err := check(mod)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("testmap.tsv (%d problems):\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

func TestGoName(t *testing.T) {
	for _, c := range []struct{ file, describe, it, want string }{
		{"tests/Feature/ChunkedUploadTest.php", "chunked upload → init", "it rejects files exceeding the configured max size",
			"TestChunkedUpload_ChunkedUpload_Init_RejectsFilesExceedingTheConfiguredMaxSize"},
		{"tests/Feature/ExampleTest.php", "", "the application redirects guests to login",
			"TestExample_TheApplicationRedirectsGuestsToLogin"},
		{"tests/Feature/Settings/AppSettingsTest.php", "app settings", "it saves maintainer_email",
			"TestAppSettings_AppSettings_SavesMaintainerEmail"},
		{"tests/Unit/X.php", "", "it accepts café and 2fa",
			"TestX_AcceptsCaféAnd2fa"},
		{"tests/Unit/YTest.php", "isEnabled_ default", "item it",
			"TestY_IsEnabledDefault_ItemIt"},
	} {
		if got := GoName(c.file, c.describe, c.it); got != c.want {
			t.Errorf("GoName(%q, %q, %q) = %q, want %q", c.file, c.describe, c.it, got, c.want)
		}
	}
}

// writeModule makes a fake module folder with a test package and a golden
// file. Only TestA_One, TestWeb_Exists and TestAliased are tests `go test`
// would run.
func writeModule(t *testing.T) string {
	t.Helper()
	mod := t.TempDir()
	files := map[string]string{
		"internal/web/web_test.go": "package web\n\nimport \"testing\"\n\nfunc TestA_One(t *testing.T) {}\n\n" +
			"func TestWeb_Exists(t *testing.T) {}\n\ntype s struct{}\n\nfunc (s) TestMethod() {}\n\n" +
			"func TestMain(m *testing.M) {}\n\nfunc TestHelper(t *testing.T, n int) {}\n\nfunc TestB(t testing.TB) {}\n",
		"internal/web/ignored_test.go": "//go:build ignore\n\npackage web\n\nimport \"testing\"\n\nfunc TestGhost(t *testing.T) {}\n",
		"internal/web/alias_test.go":   "package web\n\nimport tt \"testing\"\n\nfunc TestAliased(t *tt.T) {}\n",
		"testdata/golden/x.json":       "{}\n",
	}
	for name, src := range files {
		path := filepath.Join(mod, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return mod
}

func TestCheck(t *testing.T) {
	mod := writeModule(t)
	tests := []phptests.PHPTest{
		{File: "tests/Feature/ATest.php", It: "it one"},
		{File: "tests/Feature/ATest.php", Describe: "d", It: "it two"},
		{File: "tests/Feature/BTest.php", It: "it three"},
		{File: "tests/Feature/BTest.php", It: "it four"},
		{File: "tests/Feature/BTest.php", It: "it five"},
	}
	good := func() []Row {
		return []Row{
			{Line: 1, File: "tests/Feature/ATest.php", It: "it one", Kind: KindGo, Target: "internal/web.TestA_One"},
			{Line: 2, File: "tests/Feature/ATest.php", Describe: "d", It: "it two", Kind: KindDropped, Note: "planned difference 1"},
			{Line: 3, File: "tests/Feature/BTest.php", It: "it three", Kind: KindPending, Note: "5"},
			{Line: 4, File: "tests/Feature/BTest.php", It: "it four", Kind: KindParity, Target: "internal/web.TestAliased"},
			{Line: 5, File: "tests/Feature/BTest.php", It: "it five", Kind: KindGolden, Target: "x.json#case"},
		}
	}
	if p := Check(good(), tests, 4, mod); len(p) != 0 {
		t.Fatalf("good rows: %v", p)
	}
	cases := []struct {
		name   string
		change func([]Row) []Row
		phase  int
		want   string
	}{
		{"missing row", func(r []Row) []Row { return append(r[:2], r[3:]...) }, 4, "no row for PHP test tests/Feature/BTest.php"},
		{"extra row", func(r []Row) []Row {
			return append(r, Row{Line: 4, File: "tests/Feature/CTest.php", It: "it four", Kind: KindPending, Note: "5"})
		}, 4, "no such PHP test"},
		{"duplicate row", func(r []Row) []Row { return append(r, r[0]) }, 4, "same test as line 1"},
		{"dropped without reason", func(r []Row) []Row { r[1].Note = " "; return r }, 4, "dropped without a reason"},
		{"go target missing", func(r []Row) []Row { r[0].Target = "internal/web.TestWeb_Gone"; return r }, 4, "no func TestWeb_Gone"},
		{"go target is a method", func(r []Row) []Row { r[0].Target = "internal/web.TestMethod"; return r }, 4, "no func TestMethod"},
		{"go target package missing", func(r []Row) []Row { r[0].Target = "internal/nope.TestX"; return r }, 4, "no test files"},
		{"go target malformed", func(r []Row) []Row { r[0].Target = "TestWeb_Exists"; return r }, 4, "want <package folder"},
		{"parity target missing", func(r []Row) []Row { r[0].Kind = KindParity; r[0].Target = "parity.TestNope"; return r }, 4, "parity target"},
		{"go target named otherwise", func(r []Row) []Row { r[0].Target = "internal/web.TestWeb_Exists"; return r }, 4, "must be named TestA_One"},
		{"target is TestMain", func(r []Row) []Row { r[3].Target = "internal/web.TestMain"; return r }, 4, "no func TestMain"},
		{"target takes more than t", func(r []Row) []Row { r[3].Target = "internal/web.TestHelper"; return r }, 4, "no func TestHelper"},
		{"target takes testing.TB", func(r []Row) []Row { r[3].Target = "internal/web.TestB"; return r }, 4, "no func TestB"},
		{"target in an ignored file", func(r []Row) []Row { r[3].Target = "internal/web.TestGhost"; return r }, 4, "no func TestGhost"},
		{"golden file missing", func(r []Row) []Row { r[4].Target = "nope.json#x"; return r }, 4, "no file testdata/golden/nope.json"},
		{"golden without a case", func(r []Row) []Row { r[4].Target = "x.json"; return r }, 4, "want <file under testdata/golden/>#<case>"},
		{"golden outside the folder", func(r []Row) []Row { r[4].Target = "../../go.mod#x"; return r }, 4, "want <file under"},
		{"pending for a done phase", func(r []Row) []Row { return r }, 5, "still pending, but its phase 5 is done"},
		{"pending without a phase", func(r []Row) []Row { r[2].Note = "later"; return r }, 4, "note must be its phase"},
		{"pending for phase 2", func(r []Row) []Row { r[2].Note = "2"; return r }, 1, "note must be its phase"},
		{"unknown kind", func(r []Row) []Row { r[2].Kind = "skip"; return r }, 4, "unknown kind"},
		{"golden without target", func(r []Row) []Row { r[2].Kind = KindGolden; return r }, 4, "golden target \"\""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			problems := Check(c.change(good()), tests, c.phase, mod)
			if !strings.Contains(strings.Join(problems, "\n"), c.want) {
				t.Errorf("problems %q, want one containing %q", problems, c.want)
			}
		})
	}
}

// Punctuation reads as a space, so two PHP tests can decode to one Go name.
func TestCheck_TwoTestsSameGoName(t *testing.T) {
	tests := []phptests.PHPTest{
		{File: "tests/Feature/ATest.php", It: "it saves a-b"},
		{File: "tests/Feature/ATest.php", It: "it saves a b"},
	}
	rows := []Row{
		{Line: 1, File: tests[0].File, It: tests[0].It, Kind: KindPending, Note: "5"},
		{Line: 2, File: tests[1].File, It: tests[1].It, Kind: KindPending, Note: "5"},
	}
	problems := Check(rows, tests, 2, t.TempDir())
	if !strings.Contains(strings.Join(problems, "\n"), "decodes to TestA_SavesAB, as does testmap.tsv:1") {
		t.Errorf("problems %q", problems)
	}
}

func TestReadTSV(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "t.tsv")
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	rows, err := ReadTSV(write("# c\n" + header + "\n# c2\ntests/A.php\t\tit x\tpending\t\t5\n\n"))
	if err != nil || len(rows) != 1 || rows[0].Line != 4 || rows[0].Note != "5" {
		t.Fatalf("rows %+v, %v", rows, err)
	}
	for _, bad := range []string{
		"",
		"tests/A.php\t\tit x\tpending\t\t5\n",
		header + "\ntests/A.php\tit x\tpending\t5\n",
	} {
		if _, err := ReadTSV(write(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestFormatTSV_RoundTrips(t *testing.T) {
	rows := []Row{{File: "tests/A.php", Describe: "a → b", It: "it x", Kind: KindDropped, Note: "planned difference 2"}}
	text, err := FormatTSV(rows)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "t.tsv")
	os.WriteFile(p, []byte(text), 0o644)
	got, err := ReadTSV(p)
	if err != nil || len(got) != 1 || got[0].Key() != rows[0].Key() || got[0].Note != rows[0].Note {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := FormatTSV([]Row{{File: "a\tb"}}); err == nil {
		t.Error("a tab in a field was written")
	}
}

func TestAssign_RefusesUnknownFiles(t *testing.T) {
	if _, err := Assign([]phptests.PHPTest{{File: "tests/Feature/BrandNewTest.php", It: "it x"}}); err == nil {
		t.Error("a file with no rule was assigned")
	}
}

func TestRun(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"skeleton", "tests/Feature/ExampleTest.php"}, &out, &errOut); code != 0 {
		t.Fatalf("skeleton: %d %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "TestExample_TheApplicationRedirectsGuestsToLogin\n") {
		t.Errorf("skeleton printed %q", out.String())
	}
	out.Reset()
	if code := run([]string{"skeleton", "tests/Feature/NoSuchTest.php"}, &out, &errOut); code != 1 {
		t.Errorf("skeleton of an unknown file: %d", code)
	}
	if code := run([]string{"init"}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "exists") {
		t.Errorf("init over an existing file: %d %s", code, errOut.String())
	}
	if code := run(nil, &out, &errOut); code != 2 {
		t.Errorf("no command: %d", code)
	}
}
