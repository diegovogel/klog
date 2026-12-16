package parity

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The error responses of architecture 2.8 that the app answers on its own
// routes, against testdata/golden/http_errors.json. The statuses the golden
// takes from routes it registers itself (401 and 402 aborts, 403, 429, 500,
// the model 404) are checked by the error templates' own test; the 503 by
// TestMaintenance_*; the 413 by TestHTTP_OversizedBodyIs413.
func TestHTTP_ErrorResponsesMatchGolden(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	golden := errorGolden(t)
	form := url.Values{}

	cases := []struct {
		name string
		call call
	}{
		{"400 malformed url", call{method: "GET", path: "/%FF"}},
		{"400 malformed url under a route", call{method: "GET", path: "/media/%FF"}},
		{"401 unauthenticated", call{method: "GET", path: "/"}},
		{"404 route", call{method: "GET", path: "/no-such-page"}},
		{"404 route nested with trailing slash", call{method: "GET", path: "/no/such/page/"}},
		{"404 options on an unknown path", call{method: "OPTIONS", path: "/api/x",
			header: map[string]string{"Access-Control-Request-Method": "POST", "Origin": "http://elsewhere.test"}}},
		{"405 post on a get route", call{method: "POST", path: "/offline", form: form}},
		{"405 put on a get and post route", call{method: "PUT", path: "/login", form: form}},
		{"405 overridden method", call{method: "POST", path: "/memories", form: url.Values{"_method": {"DELETE"}}}},
		{"405 delete on the root", call{method: "DELETE", path: "/"}},
		{"options on a get and post route", call{method: "OPTIONS", path: "/login"}},
		{"options on the root", call{method: "OPTIONS", path: "/"}},
		{"options on a delete route", call{method: "OPTIONS", path: "/memories/1"}},
		{"419 missing token", call{method: "POST", path: "/login", form: url.Values{"email": {"a@example.test"}}}},
	}
	for _, tc := range cases {
		for variant, accept := range map[string]string{"html": acceptHTML, "json": acceptJSON} {
			name := tc.name + " (" + variant + ")"
			k := tc.call
			k.header = map[string]string{"Accept": accept}
			for h, v := range tc.call.header {
				k.header[h] = v
			}
			// A new browser each time: no session, as in the golden.
			wantGoldenError(t, golden, name, send(t, app, app.NewClient(t), k))
		}
	}
}

// A request body over the limit (PHP's post_max_size, KLOG_MAX_REQUEST_SIZE)
// is refused before routing, on any path, without the security headers.
func TestHTTP_OversizedBodyIs413(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	golden := errorGolden(t)
	const limit = 64 << 20 // the harness pins post_max_size=64M; KLOG_MAX_REQUEST_SIZE defaults to it

	for variant, accept := range map[string]string{"html": acceptHTML, "json": acceptJSON} {
		r := send(t, app, app.NewClient(t), call{method: "POST", path: "/login",
			header: map[string]string{"Accept": accept, "Content-Type": "application/x-www-form-urlencoded"},
			body:   io.LimitReader(zeros{}, limit+1)})
		wantGoldenError(t, golden, "413 content length over post_max_size ("+variant+")", r)
	}
}

// ValidatePostSize reads CONTENT_LENGTH alone, before routing: a body over
// the limit is 413 whatever its type (one PHP never parses included), on
// any method and route, before a 404, a 405, the OPTIONS list or the token
// check. Under the limit the same requests get their usual answers.
func TestHTTP_OversizedBodyOfAnyTypeIs413(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	golden := errorGolden(t)
	const limit = 64 << 20

	for _, ct := range []string{"", "text/plain", "application/octet-stream"} {
		for _, row := range []struct {
			method, path string
			under        int
		}{
			{"POST", "/login", 419},
			{"GET", "/login", 200},
			{"POST", "/no-such-page", 404},
			{"GET", "/no-such-page", 404},
			{"POST", "/offline", 405},
			{"OPTIONS", "/login", 200},
		} {
			header := map[string]string{"Accept": acceptHTML}
			if ct != "" {
				header["Content-Type"] = ct
			}
			k := call{method: row.method, path: row.path, header: header}
			k.body = io.LimitReader(zeros{}, limit+1)
			wantGoldenError(t, golden, "413 content length over post_max_size (html)", send(t, app, app.NewClient(t), k))
			k.body = io.LimitReader(zeros{}, 1000)
			if r := send(t, app, app.NewClient(t), k); r.Status != row.under {
				t.Errorf("%s %s %q under the limit: status %d, want %d", row.method, row.path, ct, r.Status, row.under)
			}
		}
	}
}

// A body without Content-Length never reaches either app in production:
// nginx buffers it and passes its length (2.7), so ValidatePostSize and Go
// answer it as TestHTTP_OversizedBodyOfAnyTypeIs413 does. The parity
// target's php -S passes no CONTENT_LENGTH for a chunked body, so PHP there
// never answers 413; Go's handling is tested in internal/web
// (TestBody_ChunkedTransferOverLimit, TestBody_ChunkedOversizeOfAnyType).
func TestHTTP_ChunkedBodyIsTransportLevel(t *testing.T) {
	harness.GoFrom(t, 3)
	harness.SkipAllowlisted(t, "chunked-request-body")
}

// D36: a malformed percent escape is answered by Cloudflare in front of both
// apps, so neither ever sees it.
func TestHTTP_MalformedPercentEscapeIsTransportLevel(t *testing.T) {
	harness.GoFrom(t, 3)
	harness.SkipAllowlisted(t, "percent-escape-malformed")
}

// Laravel matches the path with its trailing slashes trimmed, so /login/ is
// the login page and // is the feed (architecture 2.2 step 7).
func TestHTTP_TrailingSlash(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)

	login := c.Get("/login/")
	wantStatus(t, login, 200)
	wantText(t, login, "Log in")
	wantRedirect(t, c.Get("/settings/"), "/login")
	wantRedirect(t, c.Get("//"), "/login")
}

// D38: HandleCors is gone, so a CORS preflight on /api/x is the 404 of any
// unknown path, with no CORS header.
func TestHTTP_CORSPreflightIsAnUnknownPath(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)

	preflight := send(t, app, c, call{method: "OPTIONS", path: "/api/x", header: map[string]string{
		"Access-Control-Request-Method": "POST", "Origin": "http://elsewhere.test", "Accept": acceptHTML}})
	plain := send(t, app, c, call{method: "OPTIONS", path: "/no-such-page", header: map[string]string{"Accept": acceptHTML}})
	wantStatus(t, preflight, 404)
	wantStatus(t, plain, 404)
	if preflight.Body != plain.Body {
		t.Error("the preflight's 404 page differs from an unknown path's")
	}
	for name := range preflight.Header {
		if strings.HasPrefix(name, "Access-Control-") {
			t.Errorf("CORS header %s", name)
		}
	}
	wantSecurityHeaders(t, preflight, true)
}

// A guest gets the same answer from every gated row of the route table
// (routes.json): a GET is sent to /login, a JSON GET gets 401, and any
// unsafe request without a token gets 419, since the CSRF check comes
// before the auth check. The full matrix over every principal is
// web/matrix_test.go (architecture 2.9).
func TestHTTP_GuestMatrix(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	// The database queue keeps the screenshot install routes from running
	// Composer or npm in the checkout, though a 419 never reaches them.
	app := harness.New(t, harness.Options{Env: map[string]string{"QUEUE_CONNECTION": "database"}})
	c := app.NewClient(t)
	c.AllowShellRoutes()

	checked := 0
	for _, r := range routeGolden(t) {
		// Framework rows without the web group: assets.show (TestAssets_*) and
		// Laravel's local-disk routes storage.local and storage.local.upload,
		// which the Go app does not have (see the register).
		if !r.has("App\\Http\\Middleware\\ValidateCsrfToken") {
			continue
		}
		path := routeSample(r.URI)
		for _, method := range r.Methods {
			switch method {
			case http.MethodHead:
				continue
			case http.MethodGet:
				if !r.has("Illuminate\\Auth\\Middleware\\Authenticate") {
					continue
				}
				wantRedirect(t, send(t, app, c, call{method: method, path: path, header: map[string]string{"Accept": acceptHTML}}), "/login")
				js := send(t, app, c, call{method: method, path: path, header: map[string]string{"Accept": acceptJSON}})
				if js.Status != 401 || js.Body != `{"message":"Unauthenticated."}` {
					t.Errorf("JSON GET %s: %d %q, want 401 Unauthenticated", path, js.Status, js.Body)
				}
			default:
				want := 419
				if r.Name != nil && *r.Name == "settings.screenshots.uninstall" && app.Target == harness.TargetGo {
					// Planned difference 2: the Go app has no such row
					// (architecture 2.1, row 36), so the path is unknown.
					want = 404
				}
				for _, accept := range []string{acceptHTML, acceptJSON} {
					got := send(t, app, c, call{method: method, path: path, form: url.Values{},
						header: map[string]string{"Accept": accept}})
					if got.Status != want {
						t.Errorf("%s %s (%s) without a token: %d, want %d", method, path, accept, got.Status, want)
					}
				}
			}
			checked++
		}
	}
	if checked < 30 {
		t.Errorf("checked %d rows, want the whole table", checked)
	}
	// The matrix must have found the gated rows by their middleware names.
	names := []string{}
	for _, r := range routeGolden(t) {
		if r.has("Illuminate\\Auth\\Middleware\\Authenticate") && slices.Contains(r.Methods, http.MethodGet) {
			names = append(names, r.URI)
		}
	}
	if !slices.Contains(names, "settings") {
		t.Errorf("no Authenticate GET row named settings in routes.json: %v", names)
	}
}

// GET /up is registered only when the health check is on (KLOG_HEALTH_CHECK,
// PHP's HEALTH_CHECK_ENABLED).
func TestHTTP_HealthCheck(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()

	off := harness.New(t, harness.Options{})
	wantStatus(t, off.NewClient(t).Get("/up"), 404)

	on := harness.New(t, harness.Options{Env: map[string]string{"HEALTH_CHECK_ENABLED": "true"}})
	up := on.NewClient(t).Get("/up")
	wantStatus(t, up, 200)
	wantHeader(t, up, "Content-Type", "text/html; charset=utf-8")
	wantText(t, up, "Application up")
	if !strings.Contains(up.Body, "Response rendered in ") {
		t.Error("no render time on the page")
	}
	wantSecurityHeaders(t, up, true)
}

// PHP 8.4 and later parse PUT, PATCH and DELETE bodies as a POST's
// (Symfony's createFromGlobals calls request_parse_body), so a real PATCH
// carries its _token in a urlencoded or a multipart body, and one without a
// Content-Type has no input at all (architecture 2.4). Passing the token
// check, a guest is then sent to /login.
func TestHTTP_PatchBodyIsParsedAsAPost(t *testing.T) {
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c := app.NewClient(t)
	token := c.Token("/login")
	form := url.Values{"_token": {token}}

	wantRedirect(t, send(t, app, c, call{method: "PATCH", path: "/settings/account", form: form}), "/login")
	wantStatus(t, send(t, app, c, call{method: "PATCH", path: "/settings/account", body: strings.NewReader(form.Encode())}), 419)

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("_token", token); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	wantRedirect(t, send(t, app, c, call{method: "PATCH", path: "/settings/account", body: &buf,
		header: map[string]string{"Content-Type": mw.FormDataContentType()}}), "/login")
}
