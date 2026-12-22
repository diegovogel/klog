package web_test

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// goldenRows are the routes http_errors.php registers under /__golden/.
func goldenRows() []web.Route {
	return []web.Route{
		{Method: "GET", Pattern: "/__golden/abort/{status}", Access: web.Public, Handle: func(_ http.ResponseWriter, rq *web.Request) error {
			n, _ := strconv.Atoi(rq.PathValue("status"))
			return &web.HTTPError{Status: n}
		}},
		{Method: "GET", Pattern: "/__golden/unauthorized", Access: web.Public, Handle: func(http.ResponseWriter, *web.Request) error {
			return &web.HTTPError{Status: http.StatusForbidden, Message: "This action is unauthorized."}
		}},
		{Method: "GET", Pattern: "/__golden/memories/{memory}", Access: web.Public, Bind: []string{"memory"}, Handle: func(w http.ResponseWriter, _ *web.Request) error {
			_, err := w.Write([]byte("found"))
			return err
		}},
		{Method: "GET", Pattern: "/__golden/throttled", Access: web.Public, Limit: "1", Handle: func(w http.ResponseWriter, _ *web.Request) error {
			_, err := w.Write([]byte("ok"))
			return err
		}},
		{Method: "GET", Pattern: "/__golden/server-error", Access: web.Public, Handle: func(http.ResponseWriter, *web.Request) error {
			return errors.New("golden: a server error")
		}},
	}
}

type errorCase struct {
	Name, Method, Path string
	HeadersIn          map[string]string `json:"headers_in"`
	Status             int
	Headers            map[string]string
	SecurityHeaders    bool `json:"security_headers"`
	Body               string
}

// errorRequests are the form fields and server variables of each case in
// http_errors.php.
var errorRequests = map[string]struct {
	form          url.Values
	contentLength int64
	extra         map[string]string
}{
	"404 options on an unknown path":        {extra: map[string]string{"Access-Control-Request-Method": "POST", "Origin": "http://elsewhere.test"}},
	"405 post on a get route":               {form: url.Values{}},
	"405 put on a get and post route":       {form: url.Values{}},
	"405 overridden method":                 {form: url.Values{"_method": {"DELETE"}}},
	"413 content length over post_max_size": {form: url.Values{}, contentLength: 999999999999},
	"419 missing token":                     {form: url.Values{"email": {"a@example.test"}}},
}

// laterErrorCases are http_errors.json cases this runner cannot send (they
// need state it does not build); the named test checks each one.
var laterErrorCases = map[string]string{
	"404 unknown upload on the memory store": "needs a signed-in session, the CSRF token and the store form, which this runner does not build; TestMemoriesStore_UnknownUploadJSON404 (S7) checks the case",
}

func TestErrors_SameAsPHP(t *testing.T) {
	var g struct{ Cases []errorCase }
	golden(t, "http_errors.json", &g)
	if len(g.Cases) < 40 {
		t.Fatalf("only %d cases in http_errors.json", len(g.Cases))
	}
	watched := []string{"Content-Type", "Allow", "Retry-After", "Cache-Control", "Location", "X-RateLimit-Limit", "X-RateLimit-Remaining"}
	for _, c := range g.Cases {
		t.Run(c.Name, func(t *testing.T) {
			base, _, _ := strings.Cut(c.Name, " (")
			if why, ok := laterErrorCases[base]; ok {
				t.Skip(why)
			}
			a := testkit.New(t)
			cl := client(t, a, goldenRows()...)
			if strings.HasPrefix(base, "503") {
				maintenanceOn(t, a)
			}
			spec := errorRequests[base]
			send := func() *testkit.Response {
				var r *http.Request
				if spec.form != nil {
					r = cl.Request(c.Method, c.Path, strings.NewReader(spec.form.Encode()))
					r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				} else {
					r = cl.Request(c.Method, c.Path, nil)
				}
				if spec.contentLength > 0 {
					r.ContentLength = spec.contentLength
				}
				for k, v := range c.HeadersIn {
					r.Header.Set(k, v)
				}
				for k, v := range spec.extra {
					r.Header.Set(k, v)
				}
				return cl.Do(r)
			}
			if strings.HasPrefix(base, "429") {
				send()
			}
			res := send()
			// Redirects are paths (2.8); PHP's are absolute from the Host.
			wantBody := strings.ReplaceAll(c.Body, "http://localhost/", "/")
			if res.Code != c.Status {
				t.Errorf("status %d, want %d", res.Code, c.Status)
			}
			for _, name := range watched {
				want, ok := c.Headers[name]
				if name == "Location" {
					want = strings.TrimPrefix(want, "http://localhost")
				}
				got := res.Header.Get(name)
				if !ok && got != "" || ok && got != want {
					t.Errorf("%s: %q, want %q (present %v)", name, got, want, ok)
				}
			}
			if hasSecurityHeaders(res.Header) != c.SecurityHeaders {
				t.Errorf("security headers %v, want %v", hasSecurityHeaders(res.Header), c.SecurityHeaders)
			}
			if string(res.Body) != wantBody {
				t.Errorf("body:\n%s\nwant:\n%s", res.Body, wantBody)
			}
		})
	}
}

func TestErrors_ServerErrorIsLogged(t *testing.T) {
	a := testkit.New(t)
	cl := client(t, a, goldenRows()...)
	cl.Get("/__golden/server-error").Status(500)
	cl.Get("/no-such-page").Status(404)
	logs := a.Logs()
	if !strings.Contains(logs, "golden: a server error") || !strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("the 500 is not logged as an error:\n%s", logs)
	}
	if strings.Count(logs, `"level":"ERROR"`) != 1 {
		t.Errorf("a 404 was logged as an error:\n%s", logs)
	}
}

func TestErrors_NotPortedIs500(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.ActingAs(a.CreateUser(t, "admin@example.test", "admin"))
	cl.Post("/settings/users/invite", nil, "Accept", jsonAccept).Status(500).Contains(`"message": "Server Error"`)
}
