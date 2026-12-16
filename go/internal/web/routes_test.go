package web_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

type phpRoute struct {
	Name       *string
	Methods    []string
	URI        string
	Middleware []string
	Bindings   map[string]string
	Wheres     map[string]string
}

// notInGo are PHP routes the Go table leaves out on purpose: the
// screenshot uninstall row (planned difference 2) and the local disk's
// signed-URL routes, which Laravel 12 registers for a disk with 'serve'
// and which Klog never links to.
var notInGo = map[string]bool{
	"settings.screenshots.uninstall": true,
	"storage.local":                  true,
	"storage.local.upload":           true,
}

// phpMiddleware is the middleware list Laravel gathers for a row of the
// given kind (bootstrap/app.php, routes/web.php).
func phpMiddleware(r web.Route) []string {
	if r.Access == web.Static {
		return []string{}
	}
	const (
		ill = `Illuminate\`
		app = `App\Http\Middleware\`
	)
	out := []string{
		ill + `Cookie\Middleware\EncryptCookies`,
		ill + `Cookie\Middleware\AddQueuedCookiesToResponse`,
		ill + `Session\Middleware\StartSession`,
		ill + `View\Middleware\ShareErrorsFromSession`,
		app + "ValidateCsrfToken",
	}
	throttle := func() {
		switch r.Limit {
		case "":
		case web.LimitDemoWrites, web.LimitDemoChunks:
			out = append(out, ill+`Routing\Middleware\ThrottleRequests:`+r.Limit)
		default:
			out = append(out, ill+`Routing\Middleware\ThrottleRequests:`+r.Limit+",1")
		}
	}
	switch r.Access {
	case web.Public:
		throttle()
		out = append(out, ill+`Routing\Middleware\SubstituteBindings`)
	case web.Guest:
		throttle()
		out = append(out, ill+`Routing\Middleware\SubstituteBindings`, ill+`Auth\Middleware\RedirectIfAuthenticated`)
	default:
		out = append(out, ill+`Auth\Middleware\Authenticate`)
		throttle()
		out = append(out, ill+`Routing\Middleware\SubstituteBindings`, app+"EnsureUserActive")
		if r.Access >= web.Member {
			out = append(out, app+"EnsureTwoFactorChallenge")
		}
		if r.Access == web.Admin {
			out = append(out, app+"RequireAdmin")
		}
	}
	if r.Demo {
		out = append(out, app+"BlockInDemo")
	}
	return out
}

// goPattern is a Laravel URI as a ServeMux pattern.
func goPattern(uri string, wheres map[string]string) string {
	if uri == "/" {
		return "/{$}"
	}
	p := "/" + uri
	for name, re := range wheres {
		if re == ".*" {
			p = strings.Replace(p, "{"+name+"}", "{"+name+"...}", 1)
		}
	}
	return p
}

func TestRoutes_Golden(t *testing.T) {
	var g struct {
		Verbs  []string
		Routes []phpRoute
	}
	golden(t, "routes.json", &g)
	a := testkit.New(t, testkit.WithEnv("KLOG_HEALTH_CHECK=false"))
	s := server(t, a)
	byKey := map[string]web.Route{}
	seenNotInGo := map[string]bool{}
	defer func() {
		// A route left out on purpose that PHP no longer has (D42's fix
		// landed) must leave this list too.
		for name := range notInGo {
			if !seenNotInGo[name] {
				t.Errorf("notInGo lists %q, which routes.json no longer has", name)
			}
		}
	}()
	for _, r := range s.Routes() {
		byKey[r.Method+" "+r.Pattern] = r
	}
	if want := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}; !slices.Equal(g.Verbs, want) {
		t.Errorf("Router::$verbs is %v, the Allow order assumes %v", g.Verbs, want)
	}
	matched := map[string]bool{}
	for _, p := range g.Routes {
		name := ""
		if p.Name != nil {
			name = *p.Name
		}
		if notInGo[name] {
			seenNotInGo[name] = true
			continue
		}
		method := p.Methods[0]
		if method == "GET" && !slices.Equal(p.Methods, []string{"GET", "HEAD"}) || method != "GET" && len(p.Methods) != 1 {
			t.Errorf("%s: methods %v", p.URI, p.Methods)
		}
		key := method + " " + goPattern(p.URI, p.Wheres)
		r, ok := byKey[key]
		if !ok {
			t.Errorf("PHP route %q (%s) has no Go row", name, key)
			continue
		}
		matched[key] = true
		if r.Name != name {
			t.Errorf("%s: name %q, want %q", key, r.Name, name)
		}
		if got := phpMiddleware(r); !slices.Equal(got, p.Middleware) {
			t.Errorf("%s: the row's steps stand for\n%v\nPHP gathers\n%v", key, got, p.Middleware)
		}
		var bind []string
		for k := range p.Bindings {
			bind = append(bind, k)
		}
		slices.Sort(bind)
		if got := slices.Sorted(slices.Values(r.Bind)); !slices.Equal(got, bind) {
			t.Errorf("%s: binds %v, want %v", key, got, bind)
		}
	}
	for key, r := range byKey {
		if !matched[key] && r.Access != web.Static {
			t.Errorf("Go row %s is not a PHP route", key)
		}
	}
}

// laravelSteps maps a row's step names to the Laravel middleware they stand
// for (2.2): crossOrigin and csrf are both ValidateCsrfToken; clientIP and
// body are global middleware, and multipart is PHP's engine, so they have
// no route middleware.
func laravelSteps(r web.Route, steps []string) []string {
	const (
		ill = `Illuminate\`
		app = `App\Http\Middleware\`
	)
	var out []string
	add := func(names ...string) {
		for _, n := range names {
			if len(out) == 0 || out[len(out)-1] != n {
				out = append(out, n)
			}
		}
	}
	for _, step := range steps {
		switch step {
		case "clientIP", "body", "multipart", "handler":
		case "session":
			add(ill+`Cookie\Middleware\EncryptCookies`, ill+`Cookie\Middleware\AddQueuedCookiesToResponse`,
				ill+`Session\Middleware\StartSession`, ill+`View\Middleware\ShareErrorsFromSession`)
		case "crossOrigin", "csrf":
			add(app + "ValidateCsrfToken")
		case "throttle":
			limit := r.Limit
			if limit != web.LimitDemoWrites && limit != web.LimitDemoChunks {
				limit += ",1"
			}
			add(ill + `Routing\Middleware\ThrottleRequests:` + limit)
		case "bindings":
			add(ill + `Routing\Middleware\SubstituteBindings`)
		case "guest":
			add(ill + `Auth\Middleware\RedirectIfAuthenticated`)
		case "auth":
			add(ill + `Auth\Middleware\Authenticate`)
		case "user-active":
			add(app + "EnsureUserActive")
		case "two-factor":
			add(app + "EnsureTwoFactorChallenge")
		case "admin":
			add(app + "RequireAdmin")
		case "block-in-demo":
			add(app + "BlockInDemo")
		default:
			add("unknown step " + step)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// TestPipeline_Order compares every row's built steps, as Laravel
// middleware names, with the middleware PHP gathers for that route
// (routes.json), and checks that the multipart step comes after every gate.
func TestPipeline_Order(t *testing.T) {
	var g struct{ Routes []phpRoute }
	golden(t, "routes.json", &g)
	a := testkit.New(t, testkit.WithEnv("KLOG_HEALTH_CHECK=false"))
	s := server(t, a)
	php := map[string]phpRoute{}
	for _, p := range g.Routes {
		php[p.Methods[0]+" "+goPattern(p.URI, p.Wheres)] = p
	}
	compared := 0
	for _, r := range s.Routes() {
		key := r.Method + " " + r.Pattern
		steps := s.StepNames(&r)
		if i := slices.Index(steps, "multipart"); i >= 0 {
			if next := steps[i+1]; next != "block-in-demo" && next != "handler" {
				t.Errorf("%s: multipart is followed by %s", key, next)
			}
		} else if r.Method != "GET" {
			t.Errorf("%s: an unsafe row without the multipart step", key)
		}
		p, ok := php[key]
		if !ok {
			continue
		}
		compared++
		if got := laravelSteps(r, steps); !slices.Equal(got, p.Middleware) {
			t.Errorf("%s: the steps %v stand for\n%v\nPHP gathers\n%v", key, steps, got, p.Middleware)
		}
	}
	if compared < len(g.Routes)-len(notInGo) {
		t.Errorf("compared %d rows of %d PHP routes", compared, len(g.Routes))
	}
}

func TestRoutes_PathValues(t *testing.T) {
	a := testkit.New(t)
	var got []string
	record := func(_ http.ResponseWriter, rq *web.Request) error {
		got = append(got, rq.PathValue("name")+"|"+rq.PathValue("rest"))
		return nil
	}
	cl := client(t, a,
		web.Route{Method: "GET", Pattern: "/pv/{name}", Access: web.Public, Handle: record},
		web.Route{Method: "GET", Pattern: "/pv/{name}/x/{rest...}", Access: web.Public, Handle: record},
	)
	cl.Get("/pv/a%20b").Status(200)
	cl.Get("/pv/caf%C3%A9/").Status(200)
	cl.Get("/pv/n/x/a/b/c").Status(200)
	want := []string{"a b|", "café|", "n|a/b/c"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("path values %q, want %q", got, want)
	}
}

func TestRoutes_InvalidTablePanics(t *testing.T) {
	a := testkit.New(t)
	ok := func(http.ResponseWriter, *web.Request) error { return nil }
	for name, r := range map[string]web.Route{
		"no access":             {Method: "GET", Pattern: "/x", Handle: ok},
		"no handler":            {Method: "GET", Pattern: "/x", Access: web.Public},
		"unsafe without body":   {Method: "POST", Pattern: "/x", Access: web.Public, Handle: ok},
		"settings without demo": {Method: "POST", Pattern: "/settings/x", Access: web.Admin, Body: web.AnyBody, Handle: ok},
		"static with steps":     {Method: "GET", Pattern: "/x", Access: web.Static, Limit: "1", Handle: ok},
		"duplicate":             {Method: "GET", Pattern: "/offline", Access: web.Public, Handle: ok},
		"duplicate name":        {Name: "offline", Method: "GET", Pattern: "/x", Access: web.Public, Handle: ok},
		"unknown binding":       {Method: "GET", Pattern: "/x/{tag}", Access: web.Public, Bind: []string{"tag"}, Handle: ok},
		"binding not in path":   {Method: "GET", Pattern: "/x", Access: web.Public, Bind: []string{"memory"}, Handle: ok},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_, _ = web.NewServerForTest(a.Deps(t), r)
		})
	}
}

func TestRoutes_HealthOnlyWhenEnabled(t *testing.T) {
	a := testkit.New(t, testkit.WithEnv("KLOG_HEALTH_CHECK=true"))
	res := a.Client(t).Get("/up").Status(200).Contains("Application up")
	if res.Header.Get("Set-Cookie") != "" {
		t.Error("/up starts a session")
	}
}
