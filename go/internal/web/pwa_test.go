package web_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
	"github.com/diegovogel/klog/internal/web/public"
)

type webManifest struct {
	Name            string `json:"name"`
	ShortName       string `json:"short_name"`
	StartURL        string `json:"start_url"`
	Display         string `json:"display"`
	BackgroundColor string `json:"background_color"`
	ThemeColor      string `json:"theme_color"`
	Icons           []struct {
		Sizes   string `json:"sizes"`
		Purpose string `json:"purpose"`
	} `json:"icons"`
}

func TestPwa_PWAManifest_ReturnsValidJSONWithCorrectContentType(t *testing.T) {
	var g struct {
		PWAManifest struct {
			AppName     string `json:"app_name"`
			ContentType string `json:"content_type"`
			Body        string
		} `json:"pwa_manifest"`
	}
	golden(t, "assets.json", &g)
	res := testkit.New(t).Client(t).Get("/manifest.webmanifest").Status(200)
	if got := res.Header.Get("Content-Type"); got != g.PWAManifest.ContentType {
		t.Errorf("Content-Type %q, want %q", got, g.PWAManifest.ContentType)
	}
	if g.PWAManifest.AppName != "Klog" || res.Text() != g.PWAManifest.Body {
		t.Errorf("body %s\nwant %s", res.Body, g.PWAManifest.Body)
	}
	var m webManifest
	res.JSON(&m)
}

func TestPwa_PWAManifest_UsesAppNameFromConfig(t *testing.T) {
	var m webManifest
	testkit.New(t, testkit.WithEnv("KLOG_APP_NAME=Ari Log")).Client(t).Get("/manifest.webmanifest").Status(200).JSON(&m)
	if m.Name != "Ari Log" || m.ShortName != "Ari Log" {
		t.Errorf("name %q, short_name %q", m.Name, m.ShortName)
	}
}

func TestPwa_PWAManifest_IncludesRequiredManifestFields(t *testing.T) {
	var m webManifest
	testkit.New(t).Client(t).Get("/manifest.webmanifest").JSON(&m)
	if m.Name == "" || m.ShortName == "" || len(m.Icons) == 0 {
		t.Errorf("fields missing: %+v", m)
	}
	if m.Display != "standalone" || m.StartURL != "/" || m.BackgroundColor != "#faf9f7" || m.ThemeColor != "#b45a35" {
		t.Errorf("manifest %+v", m)
	}
}

func TestPwa_PWAManifest_IncludesAllFourIconEntries(t *testing.T) {
	var m webManifest
	testkit.New(t).Client(t).Get("/manifest.webmanifest").JSON(&m)
	if len(m.Icons) != 4 {
		t.Fatalf("%d icons", len(m.Icons))
	}
	sizes, maskable := map[string]bool{}, 0
	for _, i := range m.Icons {
		sizes[i.Sizes] = true
		if i.Purpose == "maskable" {
			maskable++
		}
	}
	if !sizes["192x192"] || !sizes["512x512"] || maskable != 2 {
		t.Errorf("icons %+v", m.Icons)
	}
}

func TestPwa_PWAOfflinePage_IsAccessibleWithoutAuthentication(t *testing.T) {
	testkit.New(t).Client(t).Get("/offline").Status(200).Contains("You appear to be offline")
}

func TestPwa_PWAOfflinePage_IncludesAReloadButton(t *testing.T) {
	testkit.New(t).Client(t).Get("/offline").Status(200).Contains("Try Again")
}

var pwaMeta = []string{
	`<meta name="theme-color" content="#b45a35">`,
	`<link rel="manifest" href="/manifest.webmanifest">`,
	"apple-mobile-web-app-capable",
	"apple-touch-icon",
	"viewport-fit=cover",
}

// The feed (phase 5) is the PHP test's page for the app layout; the layout
// is rendered directly.
func TestPwa_PWAMetaTags_IncludesPWAMetaTagsInTheAuthenticatedLayout(t *testing.T) {
	s := server(t, testkit.New(t))
	b, err := s.Render("components/layouts/app", web.Page{AppName: "Klog", Locale: "en", Assets: s.Assets()})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range pwaMeta {
		if !strings.Contains(string(b), want) {
			t.Errorf("the app layout lacks %s", want)
		}
	}
}

func TestPwa_PWAMetaTags_IncludesPWAMetaTagsInThePublicLayout(t *testing.T) {
	res := testkit.New(t).Client(t).Get("/login").Status(200)
	for _, want := range pwaMeta {
		res.Contains(want)
	}
}

func servesPublic(t *testing.T, names ...string) {
	t.Helper()
	cl := testkit.New(t).Client(t)
	for _, n := range names {
		want, err := fs.ReadFile(public.FS, n)
		if err != nil {
			t.Fatalf("public.FS lacks %s: %v", n, err)
		}
		res := cl.Get("/" + n).Status(200)
		if string(res.Body) != string(want) {
			t.Errorf("/%s body differs", n)
		}
		if hasSecurityHeaders(res.Header) || res.Header.Get("Set-Cookie") != "" {
			t.Errorf("/%s: a public file gets app headers", n)
		}
	}
}

func TestPwa_PWAStaticAssets_ServesTheServiceWorkerFile(t *testing.T) { servesPublic(t, "sw.js") }
func TestPwa_PWAStaticAssets_ServesFaviconSvg(t *testing.T)           { servesPublic(t, "favicon.svg") }
func TestPwa_PWAStaticAssets_ServesAppleTouchIconPng(t *testing.T) {
	servesPublic(t, "apple-touch-icon.png")
}

func TestPwa_PWAStaticAssets_ServesAllManifestIcons(t *testing.T) {
	servesPublic(t, "icons/icon-192.png", "icons/icon-512.png", "icons/icon-maskable-192.png", "icons/icon-maskable-512.png")
}

func TestPublicFiles_OnlyExactNames(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.Get("/sw.js/").Status(404)
	cl.Get("/icons/missing.png").Status(404)
	res := cl.Get("/icons/missing.png")
	if !hasSecurityHeaders(res.Header) {
		t.Error("the app's 404 lacks security headers")
	}
	maintenanceOn(t, a)
	cl.Get("/favicon.svg").Status(200)
	cl.Get("/robots.txt").Status(200)
}

func TestSecurityHeaders_SecurityHeadersMiddleware_SetsXContentTypeOptionsNosniffOnAllResponses(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "member@example.test", store.RoleMember))
	for _, p := range []string{"/offline", "/no-such-page"} {
		if res := cl.Get(p); res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s (%d) lacks nosniff", p, res.Code)
		}
	}
}

func securityHeader(t *testing.T, name, want string) {
	t.Helper()
	res := testkit.New(t).Client(t).Get("/login").Status(200)
	if got := res.Header.Get(name); got != want {
		t.Errorf("%s %q, want %q", name, got, want)
	}
}

func TestSecurityHeaders_SecurityHeadersMiddleware_SetsXContentTypeOptionsNosniffOnGuestResponses(t *testing.T) {
	securityHeader(t, "X-Content-Type-Options", "nosniff")
}

func TestSecurityHeaders_SecurityHeadersMiddleware_SetsXFrameOptionsDENY(t *testing.T) {
	securityHeader(t, "X-Frame-Options", "DENY")
}

func TestSecurityHeaders_SecurityHeadersMiddleware_SetsReferrerPolicy(t *testing.T) {
	securityHeader(t, "Referrer-Policy", "strict-origin-when-cross-origin")
}

func TestSecurityHeaders_SecurityHeadersMiddleware_SetsPermissionsPolicy(t *testing.T) {
	securityHeader(t, "Permissions-Policy", "camera=(self), microphone=(self), geolocation=()")
}

func TestCors_CORS_AnswersAPreflightOnApiAsAnyUnknownPathWithoutCORSHeaders(t *testing.T) {
	cl := testkit.New(t).Client(t)
	h := []string{"Origin", "http://evil.example", "Access-Control-Request-Method", "POST"}
	do := func(p string) *testkit.Response {
		r := cl.Request("OPTIONS", p, nil)
		r.Header.Set(h[0], h[1])
		r.Header.Set(h[2], h[3])
		return cl.Do(r)
	}
	preflight := do("/api/x").Status(404)
	unknown := do("/some-other-unknown")
	if string(preflight.Body) != string(unknown.Body) {
		t.Error("the preflight answer differs from any unknown path's")
	}
	for _, res := range []*testkit.Response{preflight, unknown} {
		for k := range res.Header {
			if strings.HasPrefix(strings.ToLower(k), "access-control-") {
				t.Errorf("CORS header %s", k)
			}
		}
	}
}

func TestHealthCheck_HealthCheck_IsDisabledByDefault(t *testing.T) {
	testkit.New(t).Client(t).Get("/up").Status(404)
}
