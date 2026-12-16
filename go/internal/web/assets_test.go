package web_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
	"github.com/diegovogel/klog/internal/web/assets"
)

func cacheControlDirectives(h string) []string {
	var out []string
	for d := range strings.SplitSeq(h, ",") {
		out = append(out, strings.TrimSpace(d))
	}
	slices.Sort(out)
	return out
}

func expectNotCacheable(t *testing.T, res *testkit.Response) {
	t.Helper()
	cc := res.Header.Get("Cache-Control")
	for _, bad := range []string{"immutable", "max-age", "public"} {
		if strings.Contains(cc, bad) {
			t.Errorf("an error response carries Cache-Control %q", cc)
		}
	}
}

func TestAssetManifest_AssetLookup_ListsTheRealEntryPointsOfTheApp(t *testing.T) {
	s := server(t, testkit.New(t))
	for _, f := range []string{"css/app.css", "js/app.js"} {
		if _, ok := s.Assets().Lookup(f); !ok {
			t.Errorf("the manifest lacks %s", f)
		}
		if _, err := fs.Stat(assets.FS, f); err != nil {
			t.Errorf("assets.FS lacks %s: %v", f, err)
		}
	}
}

func TestAssetManifest_AssetLookup_IsSharedAsASingleton(t *testing.T) {
	s := server(t, testkit.New(t))
	if s.Assets() != s.Assets() {
		t.Error("Assets() builds a new manifest each call")
	}
}

func TestAssetRoute_AssetRoute_ServesEachFileFromItsVersionedAddress(t *testing.T) {
	a := testkit.New(t)
	s := server(t, a)
	cl := testkit.NewClient(t, a, s)
	for _, c := range []struct{ name, path, contentType string }{
		{"entry stylesheet", "css/app.css", "text/css; charset=utf-8"},
		{"entry script", "js/app.js", "text/javascript; charset=utf-8"},
		{"nested stylesheet", "css/components/memory-card.css", "text/css; charset=utf-8"},
		{"nested script", "js/lib/http.js", "text/javascript; charset=utf-8"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := cl.Get(s.Assets().URL(c.path)).Status(200)
			if got := res.Header.Get("Content-Type"); got != c.contentType {
				t.Errorf("Content-Type %q", got)
			}
			if res.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Error("no nosniff")
			}
			if got := cacheControlDirectives(res.Header.Get("Cache-Control")); !slices.Equal(got, []string{"immutable", "max-age=31536000", "public"}) {
				t.Errorf("Cache-Control %v", got)
			}
			want, err := os.ReadFile(filepath.Join("..", "..", "..", "resources", filepath.FromSlash(c.path)))
			if err != nil {
				t.Fatal(err)
			}
			if string(res.Body) != string(want) {
				t.Error("the body is not the PHP app's file")
			}
		})
	}
}

func TestAssetRoute_AssetRoute_UsesARootRelativeAddressWithTheVersionInThePath(t *testing.T) {
	s := server(t, testkit.New(t))
	if got, want := s.Assets().URL("css/app.css"), "/assets/"+s.Assets().Version()+"/css/app.css"; got != want {
		t.Errorf("URL %q, want %q", got, want)
	}
}

func TestAssetRoute_AssetRoute_StartsNoSessionAndSetsNoCookie(t *testing.T) {
	a := testkit.New(t)
	s := server(t, a)
	cl := testkit.NewClient(t, a, s)
	if res := cl.Get(s.Assets().URL("css/app.css")).Status(200); res.Header.Get("Set-Cookie") != "" {
		t.Error("the asset response sets a cookie")
	}
	if res := cl.Get("/login").Status(200); res.Header.Get("Set-Cookie") == "" {
		t.Error("the login page sets no cookie")
	}
}

func TestAssetRoute_AssetRoute_IsRegisteredOutsideTheWebMiddlewareGroup(t *testing.T) {
	s := server(t, testkit.New(t))
	for _, r := range s.Routes() {
		if r.Name == "assets.show" {
			if r.Access != web.Static || !slices.Equal(s.StepNames(&r), []string{"clientIP", "handler"}) {
				t.Errorf("assets.show runs %v", s.StepNames(&r))
			}
			return
		}
	}
	t.Error("no assets.show row")
}

func TestAssetRoute_AssetRoute_KeepsServingAssetsWhileTheAppIsInMaintenanceMode(t *testing.T) {
	a := testkit.New(t)
	s := server(t, a)
	cl := testkit.NewClient(t, a, s)
	maintenanceOn(t, a)
	cl.Get("/login").Status(503)
	res := cl.Get(s.Assets().URL("css/app.css")).Status(200)
	if got := cacheControlDirectives(res.Header.Get("Cache-Control")); !slices.Equal(got, []string{"immutable", "max-age=31536000", "public"}) {
		t.Errorf("Cache-Control %v", got)
	}
	cl.Get("/assets/0000000000000000/css/app.css").Status(404)
}

func TestAssetRoute_AssetRoute_DoesNotLetAnErrorBeCached(t *testing.T) {
	for _, m := range []string{"POST", "DELETE"} {
		t.Run(m, func(t *testing.T) {
			a := testkit.New(t)
			s := server(t, a)
			cl := testkit.NewClient(t, a, s)
			res := cl.Do(cl.Request(m, s.Assets().URL("css/app.css"), nil)).Status(405)
			expectNotCacheable(t, res)
		})
	}
}

func TestAssetRoute_AssetRoute_Returns404ForAVersionThatIsNotTheCurrentOne(t *testing.T) {
	a := testkit.New(t)
	s := server(t, a)
	v := s.Assets().Version()
	for _, c := range []struct{ name, version string }{
		{"another hash", "0000000000000000"},
		{"a word", "latest"},
		{"the current version in upper case", strings.ToUpper(v)},
		{"the current version with a suffix", v + "0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := testkit.NewClient(t, a, s)
			expectNotCacheable(t, cl.Get("/assets/"+c.version+"/css/app.css").Status(404))
		})
	}
}

func TestAssetRoute_AssetRoute_Returns404ForAPathThatIsNotAnAssetFile(t *testing.T) {
	a := testkit.New(t)
	s := server(t, a)
	v := s.Assets().Version()
	for _, c := range []struct{ name, path string }{
		{"unknown stylesheet", "css/missing.css"},
		{"unknown script", "js/missing.js"},
		{"folder", "css"},
		{"folder with a slash", "css/"},
		{"asset in upper case", "CSS/APP.CSS"},
		{"php file", "js/app.php"},
		{"php file outside the folders", "../app/Models/User.php"},
		{"blade view", "views/memory-feed.blade.php"},
		{"blade view through a parent folder", "css/../views/memory-feed.blade.php"},
		{"blade view, encoded parent folder", "css/%2e%2e/views/memory-feed.blade.php"},
		{"asset through a parent folder", "css/../css/app.css"},
		{"asset through a current folder", "css/./app.css"},
		{"asset with a doubled slash", "css//app.css"},
		{"parent folders", "../../.env"},
		{"parent folders from an asset folder", "css/../../.env"},
		{"encoded slashes", "..%2F..%2F.env"},
		{"encoded dots", "%2e%2e/%2e%2e/.env"},
		{"encoded dots and slashes", "%2e%2e%2f%2e%2e%2f.env"},
		{"double-encoded slashes", "..%252F..%252F.env"},
		{"double-encoded dots", "%252e%252e/%252e%252e/.env"},
		{"encoded backslashes", "css%5C..%5C..%5C.env"},
		{"overlong dots", "....//....//.env"},
		{"absolute path", "/etc/passwd"},
		{"encoded absolute path", "%2Fetc%2Fpasswd"},
		{"null byte", "css/app.css%00.php"},
		{"env file", ".env"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := testkit.NewClient(t, a, s)
			expectNotCacheable(t, cl.Get("/assets/"+v+"/"+c.path).Status(404))
		})
	}
}

func TestAssetRoute_LayoutAssetTags_LinksTheVersionedStylesheetAndModuleScript(t *testing.T) {
	a := testkit.New(t)
	s := server(t, a)
	for _, c := range []struct{ name, layout string }{
		{"public layout, login page", "components/layouts/public"},
		{"app layout, feed", "components/layouts/app"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, err := s.Render(c.layout, web.Page{AppName: "Klog", Locale: "en", Assets: s.Assets()})
			if err != nil {
				t.Fatal(err)
			}
			html := string(b)
			for _, want := range []string{
				`<link rel="stylesheet" href="` + s.Assets().URL("css/app.css") + `">`,
				`<script type="module" src="` + s.Assets().URL("js/app.js") + `"></script>`,
			} {
				if !strings.Contains(html, want) {
					t.Errorf("lacks %s", want)
				}
			}
			if strings.Contains(html, "/build/") {
				t.Error("links /build/")
			}
		})
	}
	// The login page itself, through the route.
	testkit.NewClient(t, a, s).Get("/login").Status(200).Contains(`<link rel="stylesheet" href="` + s.Assets().URL("css/app.css") + `">`)
}

func TestAssets_SameAsPHP(t *testing.T) {
	var g struct {
		Version   string
		Responses []struct {
			Name, Method, Path string
			HeadersIn          map[string]string `json:"headers_in"`
			Status             int
			Headers            map[string]string
			BodySHA256         string `json:"body_sha256"`
		}
	}
	golden(t, "assets.json", &g)
	a := testkit.New(t)
	s := server(t, a)
	if s.Assets().Version() != g.Version {
		t.Fatalf("version %s, PHP %s: run go run ./tools/syncassets", s.Assets().Version(), g.Version)
	}
	for _, c := range g.Responses {
		if _, ok := c.HeadersIn["If-Range"]; ok {
			continue // depends on the file's modification time
		}
		t.Run(c.Name, func(t *testing.T) {
			cl := testkit.NewClient(t, a, s)
			r := cl.Request(c.Method, c.Path, nil)
			for k, v := range c.HeadersIn {
				r.Header.Set(k, v)
			}
			res := cl.Do(r)
			if res.Code != c.Status {
				t.Errorf("status %d, want %d", res.Code, c.Status)
			}
			for k, want := range c.Headers {
				if got := res.Header.Get(k); got != want {
					t.Errorf("%s %q, want %q", k, got, want)
				}
			}
			if c.Status < 300 || c.Status == http.StatusRequestedRangeNotSatisfiable {
				sum := sha256.Sum256(res.Body)
				if hex.EncodeToString(sum[:]) != c.BodySHA256 {
					t.Error("body differs")
				}
			}
		})
	}
}

func TestAssets_VersionMatchesPHP(t *testing.T) {
	var g struct {
		Version string
		Files   []string
	}
	golden(t, "assets.json", &g)
	s := server(t, testkit.New(t))
	if s.Assets().Version() != g.Version || !slices.Equal(s.Assets().Files(), g.Files) {
		t.Errorf("version %s with %d files, PHP %s with %d: run go run ./tools/syncassets",
			s.Assets().Version(), len(s.Assets().Files()), g.Version, len(g.Files))
	}
}
