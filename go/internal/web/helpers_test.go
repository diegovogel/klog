package web_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

const (
	htmlAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	jsonAccept = "application/json"
)

// server builds the app's server with test-only rows appended.
func server(t testing.TB, a *testkit.App, rows ...web.Route) *web.Server {
	t.Helper()
	s, err := web.NewServerForTest(a.Deps(t), rows...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// client is a testkit client over a server with test-only rows.
func client(t *testing.T, a *testkit.App, rows ...web.Route) *testkit.Client {
	t.Helper()
	return testkit.NewClient(t, a, server(t, a, rows...))
}

// probeClient is a client over a server with the /probe row, the
// stand-in for GET / (web.ProbeRow).
func probeClient(t *testing.T, a *testkit.App) *testkit.Client {
	t.Helper()
	return client(t, a, web.ProbeRow())
}

// golden reads data of testdata/golden/name into v.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Data json.RawMessage }
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(file.Data, v); err != nil {
		t.Fatal(err)
	}
}

// maintenanceOn writes the marker `klog maintenance on` writes.
func maintenanceOn(t *testing.T, a *testkit.App) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(a.Config.DataDir, "maintenance"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hasSecurityHeaders(h http.Header) bool { return h.Get("X-Frame-Options") != "" }
