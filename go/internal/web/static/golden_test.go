package static

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/web/assets"
)

// assetsGolden is testdata/golden/assets.json, written by
// go/tools/golden/php/assets.php.
type assetsGolden struct {
	Data struct {
		Version   string   `json:"version"`
		Files     []string `json:"files"`
		Responses []struct {
			Name      string            `json:"name"`
			Method    string            `json:"method"`
			Path      string            `json:"path"`
			HeadersIn map[string]string `json:"headers_in"`
			Status    int               `json:"status"`
			Headers   map[string]string `json:"headers"`
			BodySHA   string            `json:"body_sha256"`
		} `json:"responses"`
		PWA struct {
			AppName     string `json:"app_name"`
			ContentType string `json:"content_type"`
			Body        string `json:"body"`
		} `json:"pwa_manifest"`
	} `json:"data"`
}

func loadAssetsGolden(t *testing.T) assetsGolden {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "assets.json"))
	if err != nil {
		t.Fatal(err)
	}
	var g assetsGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if g.Data.Version == "" || len(g.Data.Responses) == 0 {
		t.Fatal("assets.json has no data")
	}
	return g
}

// phpResources is the PHP app's resources folder, which assets.json was
// written from. After cutover the PHP tree is gone and these tests skip.
func phpResources(t *testing.T) fs.FS {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "..", "resources")
	if _, err := os.Stat(filepath.Join(dir, "css", "app.css")); err != nil {
		t.Skipf("no PHP resources folder: %v", err)
	}
	return os.DirFS(dir)
}

func TestAssets_VersionSameAsPHP(t *testing.T) {
	g := loadAssetsGolden(t)
	m := manifestOf(t, phpResources(t))
	if m.Version() != g.Data.Version {
		t.Errorf("version %s, PHP %s", m.Version(), g.Data.Version)
	}
	if !slices.Equal(m.Files(), g.Data.Files) {
		t.Errorf("files %v, PHP %v", m.Files(), g.Data.Files)
	}
}

// TestAssets_EmbeddedVersionSameAsPHP: the binary's copies (synced by
// tools/syncassets) give the version PHP computes.
func TestAssets_EmbeddedVersionSameAsPHP(t *testing.T) {
	g := loadAssetsGolden(t)
	if v := manifestOf(t, assets.FS).Version(); v != g.Data.Version {
		t.Errorf("embedded version %s, PHP %s; run go run ./tools/syncassets", v, g.Data.Version)
	}
}

// fileHeaders are the headers ServeContent decides; the rest of a PHP asset
// response comes from middleware.
var fileHeaders = []string{"Content-Type", "Cache-Control", "Content-Length", "Accept-Ranges", "Content-Range"}

func TestServeContent_SameAsPHP(t *testing.T) {
	g := loadAssetsGolden(t)
	fsys := phpResources(t)
	m := manifestOf(t, fsys)
	prefix := "/assets/" + g.Data.Version + "/"
	n := 0
	for _, c := range g.Data.Responses {
		if c.Status == http.StatusNotFound {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			p, ok := m.Lookup(strings.TrimPrefix(c.Path, prefix))
			if !ok {
				t.Fatalf("%s is not in the manifest", c.Path)
			}
			body, err := fs.ReadFile(fsys, p)
			if err != nil {
				t.Fatal(err)
			}
			// PHP sends the file's time; the If-Range case carries it.
			mod := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
			if v, ok := c.HeadersIn["If-Range"]; ok && c.Name == "if-range matches" {
				if mod, err = http.ParseTime(v); err != nil {
					t.Fatal(err)
				}
			}
			r := httptest.NewRequest(c.Method, c.Path, nil)
			for k, v := range c.HeadersIn {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			ServeContent(w, r, bytes.NewReader(body), int64(len(body)), FileOptions{
				ContentType: ContentType(p), CacheControl: AssetCacheControl, ModTime: mod,
			})
			if w.Code != c.Status {
				t.Errorf("status %d, PHP %d", w.Code, c.Status)
			}
			for _, h := range fileHeaders {
				want, inPHP := c.Headers[h]
				got, inGo := w.Header()[h]
				if inPHP != inGo || inGo && (len(got) != 1 || got[0] != want) {
					t.Errorf("%s: Go %q (%v), PHP %q (%v)", h, got, inGo, want, inPHP)
				}
			}
			for h := range w.Header() {
				if !slices.Contains(fileHeaders, h) && h != "Last-Modified" {
					t.Errorf("Go sends %s, which PHP's file response does not", h)
				}
			}
			if lm := w.Header().Get("Last-Modified"); lm != mod.Format(http.TimeFormat) {
				t.Errorf("Last-Modified %q", lm)
			}
			sum := sha256.Sum256(w.Body.Bytes())
			if got := hex.EncodeToString(sum[:]); got != c.BodySHA {
				t.Errorf("body sha256 %s, PHP %s (%d bytes)", got, c.BodySHA, w.Body.Len())
			}
		})
		n++
	}
	if n < 10 {
		t.Fatalf("only %d file responses in assets.json", n)
	}
}

func TestServeContent_DefaultsAndOptions(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/media/x", nil)
	w := httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{Disposition: `inline; filename="a.txt"`})
	h := w.Header()
	if h.Get("Content-Type") != "application/octet-stream" || h.Get("Content-Disposition") != `inline; filename="a.txt"` ||
		h.Get("Cache-Control") != "" || h.Get("Last-Modified") != "" || w.Body.String() != "hello" {
		t.Fatalf("headers %v, body %q", h, w.Body.String())
	}

	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{ContentType: "text/plain"})
	if ct := w.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type %q: Response::prepare adds the charset to a text/ type", ct)
	}
	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{ContentType: "TEXT/plain; Charset=latin1"})
	if ct := w.Header().Get("Content-Type"); ct != "TEXT/plain; Charset=latin1" {
		t.Fatalf("Content-Type %q", ct)
	}

	// An empty file ignores the range: the full 200.
	r = httptest.NewRequest(http.MethodGet, "/x", nil)
	r.Header.Set("Range", "bytes=0-")
	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader(""), 0, FileOptions{})
	if w.Code != http.StatusOK || w.Header().Get("Content-Length") != "0" {
		t.Fatalf("empty file with a range: %d %v", w.Code, w.Header())
	}

	// A start past the int range saturates, as PHP's (int) cast does.
	r.Header.Set("Range", "bytes=99999999999999999999999-")
	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{})
	if w.Code != http.StatusRequestedRangeNotSatisfiable || w.Header().Get("Content-Range") != "bytes */5" {
		t.Fatalf("huge start: %d %v", w.Code, w.Header())
	}
	r.Header.Set("Range", "bytes=-99999999999999999999999")
	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{})
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Range") != "bytes 0-4/5" || w.Body.String() != "hello" {
		t.Fatalf("huge suffix: %d %v %q", w.Code, w.Header(), w.Body.String())
	}

	// An If-Range without a Last-Modified never matches.
	r.Header.Set("Range", "bytes=0-1")
	r.Header.Set("If-Range", "")
	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{})
	if w.Code != http.StatusOK {
		t.Fatalf("If-Range without Last-Modified: %d", w.Code)
	}

	// Accept-Ranges is none on an unsafe method, and a POST never ranges.
	r = httptest.NewRequest(http.MethodPost, "/x", nil)
	r.Header.Set("Range", "bytes=0-1")
	w = httptest.NewRecorder()
	ServeContent(w, r, strings.NewReader("hello"), 5, FileOptions{})
	if w.Code != http.StatusOK || w.Header().Get("Accept-Ranges") != "none" || w.Body.String() != "hello" {
		t.Fatalf("POST: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if w.Header().Get("Content-Length") != strconv.Itoa(5) {
		t.Fatalf("Content-Length %q", w.Header().Get("Content-Length"))
	}
}

func TestPWAManifest_SameAsPHP(t *testing.T) {
	g := loadAssetsGolden(t)
	if got := string(PWAManifest(g.Data.PWA.AppName)); got != g.Data.PWA.Body {
		t.Errorf("body\n%s\nPHP\n%s", got, g.Data.PWA.Body)
	}
	if PWAContentType != g.Data.PWA.ContentType {
		t.Errorf("content type %q, PHP %q", PWAContentType, g.Data.PWA.ContentType)
	}
}

// TestPWAManifest_EncodesAsPHP checks the name encoding against what
// json_encode writes with no flags (escaped slash, lowercase \u escapes,
// surrogate pairs past the BMP), and that the result is valid JSON.
func TestPWAManifest_EncodesAsPHP(t *testing.T) {
	bs := `\`
	for in, want := range map[string]string{
		"Klog":           `"Klog"`,
		`a/b"c\d`:        `"a\/b\"c\\d"`,
		"Fam\xc3\xadlia": `"Fam` + bs + `u00edlia"`,
		"<&'>":           `"<&'>"`,
		"\U0001F600":     `"` + bs + `ud83d` + bs + `ude00"`,
		"\t\x01":         `"\t\u0001"`,
	} {
		if got := string(AppendJSONString(nil, in, true)); got != want {
			t.Errorf("AppendJSONString(%q) = %s, want %s", in, got, want)
		}
	}
	var v struct{ Name, ShortName string }
	if err := json.Unmarshal(PWAManifest("Família/\U0001F600"), &v); err != nil || v.Name != "Família/\U0001F600" {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestContentType_PublicFiles(t *testing.T) {
	// The types PHP's built-in server sends for public/, the parity target.
	for name, want := range map[string]string{
		"sw.js":                  "application/javascript",
		"/sw.js":                 "application/javascript",
		"robots.txt":             "text/plain; charset=UTF-8",
		"favicon.ico":            "image/vnd.microsoft.icon",
		"favicon.svg":            "image/svg+xml",
		"favicon-96x96.png":      "image/png",
		"apple-touch-icon.png":   "image/png",
		"icons/icon-192.png":     "image/png",
		"css/app.css":            "text/css; charset=utf-8",
		"js/components/x.js":     "text/javascript; charset=utf-8",
		"icons/unknown.bin":      "application/octet-stream",
		"js/not-a-script.png":    "image/png",
		"css/not-a-sheet.js.map": "application/octet-stream",
	} {
		if got := ContentType(name); got != want {
			t.Errorf("ContentType(%q) = %q, want %q", name, got, want)
		}
	}
}
