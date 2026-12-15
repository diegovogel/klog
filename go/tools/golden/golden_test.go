package main

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
	"github.com/diegovogel/klog/tools/internal/phptests"
)

const sampleList = `
   INFO  Available tests:

 - P\Tests\Feature\ChunkedUploadTest::__pest_evaluable__chunked_upload__→__init__→_it_rejects_files_exceeding_the_configured_max_size
 - P\Tests\Feature\Settings\AppSettingsTest::__pest_evaluable__app_settings__→_it_saves_maintainer__email
 - P\Tests\Feature\ExampleTest::__pest_evaluable_the_application_redirects_guests_to_login
 - P\Tests\Unit\HostValidatorTest::__pest_evaluable_it_rejects_non_public_hosts"dataset "loopback""
 - P\Tests\Unit\HostValidatorTest::__pest_evaluable_it_rejects_non_public_hosts"dataset "link-local""
 - P\Tests\Unit\MimeTypeTest::__pest_evaluable__mime__type__→_it_resolves_extensions"(true)"
 - P\Tests\Unit\MimeTypeTest::__pest_evaluable__mime__type__→_it_resolves_extensions"(false)"
 - P\Tests\Feature\SearchServiceTest::__pest_evaluable__search__→_it_matches_Café_and_naïve_spellings
`

func TestParseListTests(t *testing.T) {
	got, err := phptests.ParseListTests(strings.NewReader(sampleList))
	if err != nil {
		t.Fatal(err)
	}
	want := []phptests.PHPTest{
		{File: "tests/Feature/ChunkedUploadTest.php", Describe: "chunked upload → init", It: "it rejects files exceeding the configured max size"},
		{File: "tests/Feature/Settings/AppSettingsTest.php", Describe: "app settings", It: "it saves maintainer_email"},
		{File: "tests/Feature/ExampleTest.php", It: "the application redirects guests to login"},
		{File: "tests/Unit/HostValidatorTest.php", It: "it rejects non public hosts", Datasets: []string{"loopback", "link-local"}},
		{File: "tests/Unit/MimeTypeTest.php", Describe: "mime_type", It: "it resolves extensions", Datasets: []string{"(true)", "(false)"}},
		{File: "tests/Feature/SearchServiceTest.php", Describe: "search", It: "it matches Café and naïve spellings"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// Pest ends the list with a "." on its last line, whatever that line is.
func TestParseListTests_FinalPeriod(t *testing.T) {
	for name, c := range map[string]struct {
		list string
		want phptests.PHPTest
	}{
		"plain": {" - P\\Tests\\Feature\\XTest::__pest_evaluable_it_should_have_a_screenshot.\n",
			phptests.PHPTest{File: "tests/Feature/XTest.php", It: "it should have a screenshot"}},
		"dataset": {" - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x\"dataset \"a.b\"\".\n",
			phptests.PHPTest{File: "tests/Feature/XTest.php", It: "it x", Datasets: []string{"a.b"}}},
	} {
		got, err := phptests.ParseListTests(strings.NewReader(c.list))
		if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], c.want) {
			t.Errorf("%s: got %+v, %v; want %+v", name, got, err, c.want)
		}
	}
}

func TestParseListTests_RefusesWhatItCannotDecode(t *testing.T) {
	for name, list := range map[string]string{
		"empty":                  "\n   INFO  Available tests:\n\n",
		"two tests decode same":  " - P\\Tests\\Feature\\XTest::__pest_evaluable_it_does_a_b\n - P\\Tests\\Feature\\XTest::__pest_evaluable_it_does_a_b\n",
		"plain and dataset":      " - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x\n - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x\"(1)\"\n",
		"not under Tests":        " - P\\App\\XTest::__pest_evaluable_it_x\n",
		"not an evaluable name":  " - P\\Tests\\Feature\\XTest::testSomething\n",
		"describe without ticks": " - P\\Tests\\Feature\\XTest::__pest_evaluable_x_→_it_y\n",
		"unterminated dataset":   " - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x\"(1)\n",
		"byte outside the name":  " - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x.y\n",
		"two final periods":      " - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x..\n",
	} {
		if _, err := phptests.ParseListTests(strings.NewReader(list)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDatasetSources(t *testing.T) {
	tests := []phptests.PHPTest{
		{File: "tests/Unit/MimeTypeTest.php", It: "it x", Datasets: []string{
			`(App\Enums\MimeType Enum (JPEG, 'image/jpeg'))`, `(App\Enums\MimeType Enum (PNG, 'image/png'))`}},
		{File: "tests/Unit/YTest.php", It: "it y", Datasets: []string{"loopback", `(App\Models\User Object (...))`}},
	}
	got := phptests.DatasetSources(tests)
	want := []string{"app/Enums/MimeType.php", "app/Models/User.php"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestDiffSources(t *testing.T) {
	got := phptests.DiffSources(map[string]string{"a": "1", "b": "2", "c": "3"}, map[string]string{"a": "1", "b": "9", "d": "4"})
	want := []string{"added d", "changed b", "removed c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

// TestGolden_SourcesCurrent fails when a file that decides Pest's list (a
// test file, phpunit.xml, an app class named in a dataset case, Pest's
// version) changed, appeared or went away since php_tests.json was
// written: run `go run ./tools/golden` and update testmap.tsv.
func TestGolden_SourcesCurrent(t *testing.T) {
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	repo, err := harness.RepoDir()
	if err != nil {
		t.Fatal(err)
	}
	if !phptests.PHPTreePresent(repo) {
		t.Skip("the PHP tree is gone; the goldens are fixed data")
	}
	golden, err := phptests.Load(filepath.Join(mod, phptests.GoldenPath))
	if err != nil {
		t.Fatal(err)
	}
	current, err := phptests.SourceHashes(repo, phptests.AppSources(golden.Meta.Sources))
	if err != nil {
		t.Fatal(err)
	}
	diff := phptests.DiffSources(golden.Meta.Sources, current)
	pest, err := phptests.PestVersion(repo)
	if err != nil {
		t.Fatal(err)
	}
	if pest != golden.Meta.PestVersion {
		diff = append(diff, fmt.Sprintf("pestphp/pest is %s in composer.lock, the golden was written with %s", pest, golden.Meta.PestVersion))
	}
	if len(diff) > 0 {
		t.Fatalf("php_tests.json is stale; run `go run ./tools/golden` from go/ and update testmap.tsv:\n  %s",
			strings.Join(diff, "\n  "))
	}
}
