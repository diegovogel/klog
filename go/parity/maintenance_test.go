package parity

import (
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// Maintenance mode (`artisan down --retry=5`, `klog maintenance on`,
// architecture 8.4): every request is 503 with Retry-After 5 and no
// security headers, unknown paths, OPTIONS and POSTs included, except the
// assets, the public files and /up. A malformed path is still 400, as that
// check comes first. `up` brings the app back.
func TestMaintenance_DownAndUp(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{Env: map[string]string{"HEALTH_CHECK_ENABLED": "true"}})
	golden := errorGolden(t)
	c := app.NewClient(t)
	version := assetVersion(t, c)
	token := c.Token("/login")

	app.Maintenance(t, true)

	for _, tc := range []struct{ name, method, path string }{
		{"503 maintenance", "GET", "/login"},
		{"503 maintenance on an unknown path", "GET", "/no-such-page"},
		{"503 maintenance on options", "OPTIONS", "/login"},
	} {
		for variant, accept := range map[string]string{"html": acceptHTML, "json": acceptJSON} {
			r := send(t, app, c, call{method: tc.method, path: tc.path, header: map[string]string{"Accept": accept}})
			wantGoldenError(t, golden, tc.name+" ("+variant+")", r)
		}
	}
	for _, k := range []call{
		{method: "POST", path: "/login", form: failedLogin(token)},
		{method: "GET", path: "/"},
		{method: "GET", path: "/settings"},
		{method: "GET", path: "/manifest.webmanifest"},
		{method: "GET", path: "/offline"},
	} {
		r := send(t, app, c, k)
		if r.Status != 503 || r.Header.Get("Retry-After") != "5" {
			t.Errorf("%s %s: %d Retry-After %q, want 503 and 5", k.method, k.path, r.Status, r.Header.Get("Retry-After"))
		}
		wantSecurityHeaders(t, r, false)
	}
	malformed := send(t, app, c, call{method: "GET", path: "/%FF", header: map[string]string{"Accept": acceptHTML}})
	wantGoldenError(t, golden, "400 malformed url (html)", malformed)

	// Still served: the assets of a page rendered before `down`, the public
	// files and the health check.
	asset := c.Get("/assets/" + version + "/css/app.css")
	wantStatus(t, asset, 200)
	wantSecurityHeaders(t, asset, true)
	for _, path := range []string{"/robots.txt", "/sw.js", "/favicon.svg", "/icons/icon-192.png"} {
		wantStatus(t, c.Get(path), 200)
	}
	// The except list is matched against the decoded path (Request::is).
	wantStatus(t, c.Get("/%61ssets/"+version+"/css/app.css"), 200)
	wantStatus(t, c.Get("/%75p"), 200)
	up := c.Get("/up")
	wantStatus(t, up, 200)
	wantText(t, up, "Application up")

	// Idempotent, as `down` on a site already down only updates the options.
	app.Maintenance(t, true)
	wantStatus(t, c.Get("/login"), 503)

	app.Maintenance(t, false)
	login := c.Get("/login")
	wantStatus(t, login, 200)
	wantSecurityHeaders(t, login, true)
	wantRedirect(t, send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(login.Token(t))}), "/login")
}
