// Package parity is the black-box suite: every test talks to a running app
// through HTTP, its database (fixtures and row checks) and an SMTP sink, and
// nothing else, so the same test judges the PHP app and the Go port.
//
// Every test starts with harness.GoFrom(t, phase), the plan phase from which
// the Go app must pass it. Run with -target=php (default) or -target=go; on
// Go, tests above parity/GO_PHASE are skipped unless -force is given.
package parity

import (
	"net/http"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

func TestMain(m *testing.M) { harness.Main(m) }

func wantStatus(t *testing.T, r *harness.Response, status int) {
	t.Helper()
	if r.Status != status {
		t.Fatalf("status = %d, want %d\n%.400s", r.Status, status, r.Text())
	}
}

func wantRedirect(t *testing.T, r *harness.Response, to string) {
	t.Helper()
	if r.Status != http.StatusFound || r.Location() != to {
		t.Fatalf("got status %d Location %q, want 302 to %q", r.Status, r.Location(), to)
	}
}

func wantText(t *testing.T, r *harness.Response, text string) {
	t.Helper()
	if !strings.Contains(r.Text(), text) {
		t.Fatalf("page does not contain %q\n%.600s", text, r.Text())
	}
}

func wantNoText(t *testing.T, r *harness.Response, text string) {
	t.Helper()
	if strings.Contains(r.Text(), text) {
		t.Fatalf("page contains %q\n%.600s", text, r.Text())
	}
}
