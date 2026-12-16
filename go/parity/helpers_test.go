package parity

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The Accept headers of http_errors.json: a browser's and a script's.
const (
	acceptHTML = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	acceptJSON = "application/json"
)

// call is one request a test builds by hand. A "Host" header replaces the
// Host header only: the connection still goes to the instance, with the
// browser's cookies for it.
type call struct {
	method, path string
	header       map[string]string
	form         url.Values // urlencoded body, when not nil
	body         io.Reader  // any other body, with header Content-Type
}

func send(t *testing.T, app *harness.Instance, c *harness.Client, k call) *harness.Response {
	t.Helper()
	body := k.body
	if k.form != nil {
		body = strings.NewReader(k.form.Encode())
	}
	req, err := http.NewRequest(k.method, app.BaseURL+k.path, body)
	if err != nil {
		t.Fatal(err)
	}
	if k.form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	// NewRequest knows the length of strings and buffers only; without it
	// the body goes chunked, with no Content-Length.
	if lr, ok := body.(*io.LimitedReader); ok {
		req.ContentLength = lr.N
	}
	for name, value := range k.header {
		if strings.EqualFold(name, "Host") {
			if value != "" {
				req.Host = value
				for _, ck := range c.Cookies() {
					req.AddCookie(ck)
				}
			}
			continue
		}
		req.Header.Set(name, value)
	}
	return c.Do(req)
}

var failedLogins atomic.Int64

// failedLogin is a login form that fails LoginRequest's rules (an invalid
// address, no password), as the PHP tests post an empty one: the gates run
// and validation answers, before any credential check, the lockout or a
// handler of a later phase. The address differs per call so old input
// tells requests apart.
func failedLogin(token string) url.Values {
	form := url.Values{
		"email":    {fmt.Sprintf("nobody-%d", failedLogins.Add(1))},
		"password": {""},
	}
	if token != "" {
		form.Set("_token", token)
	}
	return form
}

// wantSecurityHeaders checks whether SecurityHeaders ran on the response
// (architecture 2.2 step 6).
func wantSecurityHeaders(t *testing.T, r *harness.Response, want bool) {
	t.Helper()
	if got := r.Header.Get("X-Frame-Options") != ""; got != want {
		t.Errorf("security headers present = %v, want %v", got, want)
	}
}

func wantHeader(t *testing.T, r *harness.Response, name, want string) {
	t.Helper()
	if got := r.Header.Get(name); got != want {
		t.Errorf("%s = %q, want %q", name, got, want)
	}
}

// wantNoCookie fails when the response sets the named cookie.
func wantNoCookie(t *testing.T, r *harness.Response, name string) {
	t.Helper()
	for _, c := range (&http.Response{Header: r.Header}).Cookies() {
		if c.Name == name {
			t.Errorf("the response sets the %s cookie", name)
		}
	}
}

// errorCase is one case of testdata/golden/http_errors.json.
type errorCase struct {
	Name            string            `json:"name"`
	Method          string            `json:"method"`
	Path            string            `json:"path"`
	Status          int               `json:"status"`
	Headers         map[string]string `json:"headers"`
	SecurityHeaders bool              `json:"security_headers"`
	Body            string            `json:"body"`
}

func readGolden(t *testing.T, name string, into any) {
	t.Helper()
	mod, err := harness.ModuleDir()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(mod, "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	var wrapped struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := json.Unmarshal(wrapped.Data, into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func errorGolden(t *testing.T) map[string]errorCase {
	t.Helper()
	var data struct {
		Cases []errorCase `json:"cases"`
	}
	readGolden(t, "http_errors.json", &data)
	out := map[string]errorCase{}
	for _, c := range data.Cases {
		out[c.Name] = c
	}
	return out
}

// wantGoldenError compares a response with the http_errors.json case of
// that name: status, the headers the golden keeps (Location by path, since
// the golden's host is localhost), whether the security headers are there,
// and the body byte for byte, except a redirect's, which names the host.
func wantGoldenError(t *testing.T, golden map[string]errorCase, name string, r *harness.Response) {
	t.Helper()
	want, ok := golden[name]
	if !ok {
		t.Fatalf("http_errors.json has no case %q", name)
	}
	if r.Status != want.Status {
		t.Fatalf("%s: status %d, want %d\n%.300s", name, r.Status, want.Status, r.Body)
	}
	for header, value := range want.Headers {
		got := r.Header.Get(header)
		if header == "Location" {
			got = r.Location()
			if u, err := url.Parse(value); err == nil {
				value = u.RequestURI()
			}
		}
		if got != value {
			t.Errorf("%s: %s = %q, want %q", name, header, got, value)
		}
	}
	for _, header := range []string{"Allow", "Retry-After", "Location"} {
		if _, kept := want.Headers[header]; !kept && r.Header.Get(header) != "" {
			t.Errorf("%s: unexpected %s %q", name, header, r.Header.Get(header))
		}
	}
	for header := range r.Header {
		if strings.HasPrefix(header, "Access-Control-") {
			t.Errorf("%s: CORS header %s (D38)", name, header)
		}
	}
	if got := r.Header.Get("X-Frame-Options") != ""; got != want.SecurityHeaders {
		t.Errorf("%s: security headers present = %v, want %v", name, got, want.SecurityHeaders)
	}
	if want.Status/100 != 3 && r.Body != want.Body {
		t.Errorf("%s: body differs from the golden\n got: %.400q\nwant: %.400q", name, r.Body, want.Body)
	}
}

// route is one row of testdata/golden/routes.json.
type route struct {
	Name       *string           `json:"name"`
	Methods    []string          `json:"methods"`
	URI        string            `json:"uri"`
	Middleware []string          `json:"middleware"`
	Bindings   map[string]string `json:"bindings"`
}

func (r route) has(middleware string) bool {
	for _, m := range r.Middleware {
		if m == middleware || strings.HasPrefix(m, middleware+":") {
			return true
		}
	}
	return false
}

func routeGolden(t *testing.T) []route {
	t.Helper()
	var data struct {
		Routes []route `json:"routes"`
	}
	readGolden(t, "routes.json", &data)
	if len(data.Routes) == 0 {
		t.Fatal("routes.json has no routes")
	}
	return data.Routes
}

var routeParamRE = regexp.MustCompile(`\{([^}?]+)\??\}`)

// routeSample fills a route's parameters with values that match its
// pattern; the guest checks answer before any binding is looked up.
func routeSample(uri string) string {
	return "/" + routeParamRE.ReplaceAllStringFunc(uri, func(m string) string {
		switch strings.Trim(m, "{}?") {
		case "uploadSession":
			return "00000000-0000-4000-8000-000000000000"
		case "token":
			return strings.Repeat("a", 64)
		case "filename":
			return "missing.jpg"
		default:
			return "1"
		}
	})
}

// zeros is an endless reader of zero bytes, for bodies of a given size.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// assetVersionRE finds the versioned stylesheet link of a layout.
var assetVersionRE = regexp.MustCompile(`/assets/([0-9a-f]{16})/css/app\.css`)

// assetVersion reads the asset version from the login page, as a browser
// learns it.
func assetVersion(t *testing.T, c *harness.Client) string {
	t.Helper()
	r := c.Get("/login")
	wantStatus(t, r, 200)
	m := assetVersionRE.FindStringSubmatch(r.Body)
	if m == nil {
		t.Fatalf("no versioned stylesheet link on /login\n%.600s", r.Body)
	}
	return m[1]
}

// repoFile reads a file of the PHP checkout, which the assets and public
// files are served from on PHP and copied from for Go.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	repo, err := harness.RepoDir()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
