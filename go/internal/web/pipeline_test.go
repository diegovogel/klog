package web_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web"
)

func TestPipeline_TrailingSlashTrimmed(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Get("/login/").Status(200)
	cl.Get("/offline///").Status(200)
	res := cl.Get("/no/such/page/", "Accept", jsonAccept).Status(404)
	expectMessage(t, res, "The route no/such/page could not be found.")
}

func TestPipeline_PathEncoding(t *testing.T) {
	cl := testkit.New(t).Client(t)
	res := cl.Get("/%FF", "Accept", jsonAccept).Status(400)
	expectMessage(t, res, "Malformed URL.")
	if hasSecurityHeaders(res.Header) {
		t.Error("the 400 carries security headers")
	}
	cl.Get("/login%2F").Status(404)
}

func TestPipeline_MaintenanceExemptions(t *testing.T) {
	a := testkit.New(t, testkit.WithEnv("KLOG_HEALTH_CHECK=true"))
	cl := a.Client(t)
	maintenanceOn(t, a)
	res := cl.Get("/login", "Accept", jsonAccept).Status(503)
	if res.Header.Get("Retry-After") != "5" || hasSecurityHeaders(res.Header) {
		t.Errorf("headers %v", res.Header)
	}
	cl.Get("/up").Status(200)
	cl.Get("/upx").Status(503)
	cl.Get("/sw.js").Status(200)
}

func TestPipeline_OptionsAndMethodNotAllowed(t *testing.T) {
	cl := testkit.New(t).Client(t)
	res := cl.Do(cl.Request("OPTIONS", "/login", nil)).Status(200)
	if res.Header.Get("Allow") != "GET,HEAD,POST" || len(res.Body) != 0 {
		t.Errorf("OPTIONS: %v %q", res.Header, res.Body)
	}
	res = cl.Do(cl.Request("PUT", "/login", nil)).Status(405)
	if res.Header.Get("Allow") != "GET, HEAD, POST" {
		t.Errorf("Allow %q", res.Header.Get("Allow"))
	}
}

func TestRequestLog_OneInfoRecordPerRequest(t *testing.T) {
	a := testkit.New(t)
	cl := a.Client(t)
	cl.Get("/no-such-page").Status(404)
	cl.Post("/login", url.Values{"email": {"x"}}).Status(302)
	cl.Post("/login", url.Values{"_token": {"wrong"}}).Status(419)
	type record struct {
		Level, Msg, Method, Path, Route string
		Status                          int
	}
	var reqs []record
	sc := bufio.NewScanner(strings.NewReader(a.Logs()))
	for sc.Scan() {
		var r record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			continue
		}
		if r.Level == "ERROR" {
			t.Errorf("an expected outcome was logged as an error: %s", sc.Text())
		}
		if r.Msg == "request" {
			if r.Level != "INFO" {
				t.Errorf("request record at %s", r.Level)
			}
			reqs = append(reqs, r)
		}
	}
	// The client's HEAD /offline starts the session for the first POST.
	want := []record{
		{Method: "GET", Path: "/no-such-page", Status: 404},
		{Method: "HEAD", Route: "/offline", Status: 200},
		{Method: "POST", Route: "/login", Status: 302},
		{Method: "POST", Route: "/login", Status: 419},
	}
	if len(reqs) != len(want) {
		t.Fatalf("%d request records, want %d:\n%s", len(reqs), len(want), a.Logs())
	}
	for i, w := range want {
		g := reqs[i]
		if g.Method != w.Method || g.Path != w.Path || g.Route != w.Route || g.Status != w.Status {
			t.Errorf("record %d: %+v, want %+v", i, g, w)
		}
	}
}

// A path a row matches logs the row's pattern, not the path: the invite
// token of /invites/{token} lets its holder set the account's password.
// That holds for the answers that come before the row runs too.
func TestRequestLog_NoPathValueOfAMatchedRow(t *testing.T) {
	token := strings.Repeat("Ab3", 21) + "x"
	for _, c := range []struct {
		name string
		send func(t *testing.T, a *testkit.App, cl *testkit.Client)
	}{
		{"GET", func(_ *testing.T, _ *testkit.App, cl *testkit.Client) { cl.Get("/invites/" + token) }},
		{"POST", func(_ *testing.T, _ *testkit.App, cl *testkit.Client) {
			cl.Post("/invites/"+token, url.Values{"name": {"n"}})
		}},
		{"maintenance", func(t *testing.T, a *testkit.App, cl *testkit.Client) {
			maintenanceOn(t, a)
			cl.Get("/invites/" + token + "/").Status(503)
		}},
		{"405", func(_ *testing.T, _ *testkit.App, cl *testkit.Client) {
			cl.Do(cl.Request(http.MethodPut, "/invites/"+token, nil)).Status(405)
		}},
		{"OPTIONS", func(_ *testing.T, _ *testkit.App, cl *testkit.Client) {
			cl.Do(cl.Request(http.MethodOptions, "/invites/"+token, nil)).Status(200)
		}},
		{"413", func(_ *testing.T, _ *testkit.App, cl *testkit.Client) {
			r := cl.Request(http.MethodPost, "/invites/"+token, strings.NewReader("a=b"))
			r.ContentLength = 1 << 40
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			cl.Do(r).Status(413)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			c.send(t, a, a.Client(t))
			if logs := a.Logs(); strings.Contains(logs, token) {
				t.Errorf("the invite token is in the log:\n%s", logs)
			}
			if logs := a.Logs(); !strings.Contains(logs, `"route":"/invites/{token}"`) {
				t.Errorf("no record names the invite row:\n%s", logs)
			}
		})
	}
}

// TestRequestLog_NoTokenInAnUnmatchedPath: a path that is not in canonical
// form, or that adds to /invites/{token}, matches no row and is a 404, but
// the token is still not logged: a path no row matches logs the first
// segment of its cleaned form only.
func TestRequestLog_NoTokenInAnUnmatchedPath(t *testing.T) {
	token := strings.Repeat("Ab3", 21) + "x"
	for _, c := range []struct{ path, want string }{
		{"/invites//" + token, `"path":"/invites/..."`},
		{"//invites/" + token, `"path":"/invites/..."`},
		{"/invites/./" + token, `"path":"/invites/..."`},
		{"/x/../invites/" + token, `"path":"/invites/..."`},
		{"/invites/" + token + "/..", `"path":"/invites"`},
		{"/invites/" + token + "/extra", `"path":"/invites/..."`},
		{"/nothing-here", `"path":"/nothing-here"`},
	} {
		t.Run(c.path, func(t *testing.T) {
			a := testkit.New(t)
			a.Client(t).Get(c.path).Status(404)
			logs := a.Logs()
			if strings.Contains(logs, token) {
				t.Errorf("the invite token is in the log:\n%s", logs)
			}
			if !strings.Contains(logs, c.want) {
				t.Errorf("no record has %s:\n%s", c.want, logs)
			}
		})
	}
}

func TestValidation_LoginForm(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "golden", "validation.json")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		t.Skip("testdata/golden/validation.json is not generated yet (internal/validate's golden)")
	}
	var g struct {
		Forms map[string]struct {
			Bag   string
			Cases []struct {
				Name   string
				Input  validate.Input
				Errors validate.Errors
			}
		}
	}
	golden(t, "validation.json", &g)
	form, ok := g.Forms["login"]
	if !ok || len(form.Cases) == 0 {
		t.Fatal(`validation.json has no "login" form`)
	}
	for _, c := range form.Cases {
		t.Run(c.Name, func(t *testing.T) {
			err := web.ParseLogin(c.Input)
			var ve *web.ValidationError
			if c.Errors.Empty() {
				if err != nil {
					t.Errorf("valid input refused: %v", err)
				}
				return
			}
			if !errors.As(err, &ve) {
				t.Fatalf("got %v, want a validation error", err)
			}
			if ve.Bag != form.Bag {
				t.Errorf("bag %q, want %q", ve.Bag, form.Bag)
			}
			gotJSON, _ := json.Marshal(ve.Errors)
			wantJSON, _ := json.Marshal(c.Errors)
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("errors %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

// TestLogin_RememberIsRequestBoolean: LoginRequest reads the flag with
// $this->boolean('remember'), filter_var's boolean (filter_bool.json has
// PHP's answers), so values PHP's truthiness would take as true are false.
func TestLogin_RememberIsRequestBoolean(t *testing.T) {
	const creds = "email=a%40example.com&password=secret"
	for _, c := range []struct {
		body string
		json bool
		want bool
	}{
		{creds, false, false},
		{creds + "&remember=on", false, true},
		{creds + "&remember=1", false, true},
		{creds + "&remember=+YES+", false, true},
		{creds + "&remember=false", false, false},
		{creds + "&remember=off", false, false},
		{creds + "&remember=2", false, false},
		{creds + "&remember=", false, false},
		{creds + "&remember[]=1", false, false},
		{`{"email":"a@example.com","password":"secret","remember":true}`, true, true},
		{`{"email":"a@example.com","password":"secret","remember":1.0}`, true, true},
		{`{"email":"a@example.com","password":"secret","remember":2}`, true, false},
		{`{"email":"a@example.com","password":"secret","remember":"false"}`, true, false},
		{`{"email":"a@example.com","password":"secret","remember":[1]}`, true, false},
	} {
		t.Run(c.body, func(t *testing.T) {
			var in validate.Input
			if c.json {
				in = validate.ParseJSON([]byte(c.body))
			} else {
				var err error
				if in, err = validate.ParseForm([]byte(c.body), validate.DefaultLimits); err != nil {
					t.Fatal(err)
				}
			}
			got, err := web.ParseLoginRemember(validate.Clean(in))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("remember %v, want %v", got, c.want)
			}
		})
	}
}

// TestRequestLog_SignOutKeepsTheUser: a logout or a kick drops the
// request's user, but its request record still names the user who sent it
// (section 10).
func TestRequestLog_SignOutKeepsTheUser(t *testing.T) {
	for _, c := range []struct {
		name, route string
		send        func(a *testkit.App, cl *testkit.Client, u store.User)
	}{
		{"logout", "/logout", func(_ *testkit.App, cl *testkit.Client, u store.User) {
			cl.ActingAs(u)
			cl.Post("/logout", nil).RedirectsTo("/login")
		}},
		{"kick", "/two-factor/challenge", func(_ *testkit.App, cl *testkit.Client, u store.User) {
			cl.ActingAs(u, testkit.AuthEpoch(u.SessionEpoch-1))
			cl.Get("/two-factor/challenge").RedirectsTo("/login")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			u := a.CreateUser(t, "ana@example.test", store.RoleMember)
			c.send(a, a.Client(t), u)
			var found bool
			sc := bufio.NewScanner(strings.NewReader(a.Logs()))
			for sc.Scan() {
				var r struct {
					Msg, Route string
					User       *int64
				}
				if json.Unmarshal(sc.Bytes(), &r) != nil || r.Msg != "request" || r.Route != c.route {
					continue
				}
				found = true
				if r.User == nil || *r.User != u.ID {
					t.Errorf("request record %s, want user %d", sc.Text(), u.ID)
				}
			}
			if !found {
				t.Fatalf("no request record for %s:\n%s", c.route, a.Logs())
			}
		})
	}
}
