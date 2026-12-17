package web_test

import (
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// TestDeps_SpoolDirInsideTmp: New refuses a spool folder that is not a
// clean path to a folder inside tmp/, and Deps without Media, Removals or
// Uploads.
func TestDeps_SpoolDirInsideTmp(t *testing.T) {
	a := testkit.New(t)
	for _, dir := range []string{"", "tmp", "tmp/", "tmp/..", "tmp/../x", "tmp/a/../b", "tmp/./a", "tmp/a/", "/tmp/a", "media/a", "tmpx/a"} {
		d := a.Deps(t)
		d.SpoolDir = dir
		if _, err := web.New(d); err == nil || !strings.Contains(err.Error(), "is not a folder inside tmp/") {
			t.Errorf("SpoolDir %q: %v", dir, err)
		}
	}
	for _, dir := range []string{"tmp/1", "tmp/1/http"} {
		d := a.Deps(t)
		d.SpoolDir = dir
		if _, err := web.New(d); err != nil {
			t.Errorf("SpoolDir %q: %v", dir, err)
		}
	}
	d := a.Deps(t)
	d.Media, d.Removals, d.Uploads = nil, nil, nil
	if _, err := web.New(d); err == nil || !strings.Contains(err.Error(), "Media") || !strings.Contains(err.Error(), "Removals") ||
		!strings.Contains(err.Error(), "Uploads") {
		t.Errorf("without Media, Removals and Uploads: %v", err)
	}
}
