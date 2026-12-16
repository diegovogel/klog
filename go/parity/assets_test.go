package parity

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The versioned asset path (AssetController, architecture 3.5): the
// address a page links, served as written, cacheable for a year, with no
// session and no cookie. Any other version is a 404.
func TestAssets_VersionedPathServesTheFilesAsWritten(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	version := assetVersion(t, app.NewClient(t))

	for path, contentType := range map[string]string{
		"css/app.css":      "text/css; charset=utf-8",
		"js/app.js":        "text/javascript; charset=utf-8",
		"js/lib/http.js":   "text/javascript; charset=utf-8",
		"css/layout.css":   "text/css; charset=utf-8",
		"css/pico.min.css": "text/css; charset=utf-8",
	} {
		c := app.NewClient(t)
		r := c.Get("/assets/" + version + "/" + path)
		wantStatus(t, r, 200)
		wantHeader(t, r, "Content-Type", contentType)
		wantHeader(t, r, "Cache-Control", "immutable, max-age=31536000, public")
		if len(r.Header.Values("Set-Cookie")) > 0 {
			t.Errorf("%s sets cookies: %v", path, r.Header.Values("Set-Cookie"))
		}
		wantSecurityHeaders(t, r, true)
		if r.Body != repoFile(t, "resources/"+path) {
			t.Errorf("%s: body differs from the source file", path)
		}
	}

	c := app.NewClient(t)
	for _, path := range []string{
		"/assets/0000000000000000/css/app.css",
		"/assets/" + version + "/css/missing.css",
		"/assets/" + version + "/css/../../.env",
		"/assets/" + version + "/css/app.css.map",
		"/assets/" + version + "/",
	} {
		r := c.Get(path)
		wantStatus(t, r, 404)
		wantSecurityHeaders(t, r, true)
	}
}

// The public files were served by nginx and, on the parity target, by
// php -S: no Laravel response headers, no maintenance answer.
func TestAssets_PublicFiles(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)

	for path, contentType := range map[string]string{
		"/sw.js":                       "application/javascript",
		"/robots.txt":                  "text/plain; charset=UTF-8",
		"/favicon.ico":                 "image/vnd.microsoft.icon",
		"/favicon.svg":                 "image/svg+xml",
		"/favicon-96x96.png":           "image/png",
		"/apple-touch-icon.png":        "image/png",
		"/icons/icon-192.png":          "image/png",
		"/icons/icon-maskable-512.png": "image/png",
	} {
		r := c.Get(path)
		wantStatus(t, r, 200)
		wantHeader(t, r, "Content-Type", contentType)
		wantSecurityHeaders(t, r, false)
		if len(r.Header.Values("Set-Cookie")) > 0 {
			t.Errorf("%s sets cookies", path)
		}
		if r.Body != repoFile(t, "public"+path) {
			t.Errorf("%s: body differs from the public file", path)
		}
	}
	wantStatus(t, c.Get("/icons/missing.png"), 404)

	// php -S serves an existing file for any method, without Laravel; a
	// missing one goes to Laravel, which has no such route.
	for _, method := range []string{"OPTIONS", "POST"} {
		r := send(t, app, c, call{method: method, path: "/robots.txt"})
		wantStatus(t, r, 200)
		wantSecurityHeaders(t, r, false)
		if r.Body != repoFile(t, "public/robots.txt") {
			t.Errorf("%s /robots.txt: body differs from the public file", method)
		}
		missing := send(t, app, c, call{method: method, path: "/icons/missing.png"})
		wantStatus(t, missing, 404)
		wantSecurityHeaders(t, missing, true)
		if missing.Header.Get("Allow") != "" {
			t.Errorf("%s /icons/missing.png: Allow %q", method, missing.Header.Get("Allow"))
		}
	}
}

// A non-canonical path under the current version (a doubled slash, a dot
// segment) matches Laravel's assets route, whose {path} is .*: the
// controller's exact lookup misses on GET, and other methods get the
// route's 405 or OPTIONS list.
func TestAssets_NonCanonicalPathUnderTheVersion(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)
	version := assetVersion(t, c)
	for _, path := range []string{"/css//app.css", "/css/./app.css", "/css/../css/app.css"} {
		p := "/assets/" + version + path
		for variant, accept := range map[string]string{"html": acceptHTML, "json": acceptJSON} {
			get := send(t, app, c, call{method: "GET", path: p, header: map[string]string{"Accept": accept}})
			wantStatus(t, get, 404)
			if variant == "json" && get.Body != "{\n    \"message\": \"\"\n}" {
				t.Errorf("GET %s: %q", p, get.Body)
			}
		}
		post := send(t, app, c, call{method: "POST", path: p})
		wantStatus(t, post, 405)
		wantHeader(t, post, "Allow", "GET, HEAD")
		options := send(t, app, c, call{method: "OPTIONS", path: p})
		wantStatus(t, options, 200)
		wantHeader(t, options, "Allow", "GET,HEAD")
	}
}

// The PWA routes: the web app manifest and the offline page the service
// worker falls back to.
func TestAssets_ManifestAndOfflinePage(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)

	m := c.Get("/manifest.webmanifest")
	wantStatus(t, m, 200)
	wantHeader(t, m, "Content-Type", "application/manifest+json")
	wantSecurityHeaders(t, m, true)
	var got map[string]any
	if err := json.Unmarshal([]byte(m.Body), &got); err != nil {
		t.Fatalf("manifest: %v\n%s", err, m.Body)
	}
	icon := func(src, sizes, purpose string) map[string]any {
		i := map[string]any{"src": src, "sizes": sizes, "type": "image/png"}
		if purpose != "" {
			i["purpose"] = purpose
		}
		return i
	}
	want := map[string]any{
		"name": "Klog", "short_name": "Klog", "description": "Your personal memory keeper",
		"start_url": "/", "scope": "/", "display": "standalone",
		"background_color": "#faf9f7", "theme_color": "#b45a35", "orientation": "any",
		"icons": []any{
			icon("/icons/icon-192.png", "192x192", ""),
			icon("/icons/icon-512.png", "512x512", ""),
			icon("/icons/icon-maskable-192.png", "192x192", "maskable"),
			icon("/icons/icon-maskable-512.png", "512x512", "maskable"),
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manifest:\n got %v\nwant %v", got, want)
	}
	// Laravel's JsonResponse escapes slashes: the bytes are part of parity.
	if want := `"start_url":"\/"`; !strings.Contains(m.Body, want) {
		t.Errorf("manifest does not contain %s: %s", want, m.Body)
	}

	offline := c.Get("/offline")
	wantStatus(t, offline, 200)
	wantHeader(t, offline, "Content-Type", "text/html; charset=utf-8")
	wantText(t, offline, "Offline")
	version := assetVersionRE.FindStringSubmatch(offline.Body)
	if version == nil {
		t.Error("the offline page links no versioned stylesheet")
	}
}
