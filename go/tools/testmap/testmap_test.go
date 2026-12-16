package main

import (
	"bytes"
	"strings"
	"testing"
)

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
	if code := run([]string{"init"}, &out, &errOut); code != 2 {
		t.Errorf("unknown command: %d", code)
	}
	if code := run(nil, &out, &errOut); code != 2 {
		t.Errorf("no command: %d", code)
	}
}
