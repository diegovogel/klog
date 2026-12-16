package phptests

import (
	"reflect"
	"strings"
	"testing"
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
	got, err := ParseListTests(strings.NewReader(sampleList))
	if err != nil {
		t.Fatal(err)
	}
	want := []PHPTest{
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
		want PHPTest
	}{
		"plain": {" - P\\Tests\\Feature\\XTest::__pest_evaluable_it_should_have_a_screenshot.\n",
			PHPTest{File: "tests/Feature/XTest.php", It: "it should have a screenshot"}},
		"dataset": {" - P\\Tests\\Feature\\XTest::__pest_evaluable_it_x\"dataset \"a.b\"\".\n",
			PHPTest{File: "tests/Feature/XTest.php", It: "it x", Datasets: []string{"a.b"}}},
	} {
		got, err := ParseListTests(strings.NewReader(c.list))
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
		if _, err := ParseListTests(strings.NewReader(list)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDatasetSources(t *testing.T) {
	tests := []PHPTest{
		{File: "tests/Unit/MimeTypeTest.php", It: "it x", Datasets: []string{
			`(App\Enums\MimeType Enum (JPEG, 'image/jpeg'))`, `(App\Enums\MimeType Enum (PNG, 'image/png'))`}},
		{File: "tests/Unit/YTest.php", It: "it y", Datasets: []string{"loopback", `(App\Models\User Object (...))`}},
	}
	got := DatasetSources(tests)
	want := []string{"app/Enums/MimeType.php", "app/Models/User.php"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestDiffSources(t *testing.T) {
	got := DiffSources(map[string]string{"a": "1", "b": "2", "c": "3"}, map[string]string{"a": "1", "b": "9", "d": "4"})
	want := []string{"added d", "changed b", "removed c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestCheckPinnedPHP(t *testing.T) {
	for v, ok := range map[string]bool{"8.5.13": true, "8.5.0": true, "8.4.15": false, "8.6.0": false, "8.50.1": false, "": false} {
		if err := CheckPinnedPHP(v); (err == nil) != ok {
			t.Errorf("CheckPinnedPHP(%q) = %v, want ok %v", v, err, ok)
		}
	}
}
