package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Port of tests/Feature/HttpHelperTest.php: resources/js/lib/http.js
// replaced axios, and the upload and clipping scripts depend on what it
// sends and throws. Its tests are JavaScript under tests/js (Node's built-in
// runner, no packages), run here so the Go suite runs them too, against the
// PHP tree's copy, which TestAssets_SameAsPHP keeps equal to the embedded
// one. As in PHP, a missing node skips locally and fails in CI.
func TestHttpHelper_PassesTheFetchHelperTestsUnderNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if ci := os.Getenv("CI"); ci != "" && ci != "0" {
			t.Fatal("node is required in CI")
		}
		t.Skip("node is not installed in this environment")
	}
	module, err := moduleDir()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--test", "tests/js/**/*.test.mjs")
	cmd.Dir = filepath.Dir(module)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
}
