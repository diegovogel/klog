package templates

import (
	"bytes"
	"encoding/json"
	"html/template"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

// load parses FS as internal/web's loader does: the files under components/,
// vendor/ and settings/partials/ into one base set, every other file into its
// own clone of it, each named by its path without ".tmpl".
func load(t *testing.T) map[string]*template.Template {
	t.Helper()
	base := template.New("").Funcs(Funcs())
	var pages []string
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if path.Ext(p) != ".tmpl" {
			t.Errorf("%s: only .tmpl files belong in templates", p)
			return nil
		}
		if strings.HasPrefix(p, "components/") || strings.HasPrefix(p, "vendor/") || strings.HasPrefix(p, "settings/partials/") {
			parse(t, base, p)
		} else {
			pages = append(pages, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*template.Template{}
	for _, p := range pages {
		set, err := base.Clone()
		if err != nil {
			t.Fatal(err)
		}
		parse(t, set, p)
		out[strings.TrimSuffix(p, ".tmpl")] = set
	}
	return out
}

func parse(t *testing.T, set *template.Template, p string) {
	t.Helper()
	b, err := fs.ReadFile(FS, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.New(strings.TrimSuffix(p, ".tmpl")).Parse(string(b)); err != nil {
		t.Fatalf("%s: %v", p, err)
	}
}

func execute(t *testing.T, pages map[string]*template.Template, name string, data any) string {
	t.Helper()
	set, ok := pages[name]
	if !ok {
		t.Fatalf("no page %s", name)
	}
	var buf bytes.Buffer
	if err := set.ExecuteTemplate(&buf, name, data); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return buf.String()
}

// The view models of internal/web (viewmodels.go), copied with only what the
// templates may reference, so this package needs no import of web.
type (
	assetLinks struct{}
	demoView   struct{ On bool }
	flashView  struct{ Status, Success, Error string }
	errorsView map[string][]string
	oldView    map[string]string
	page       struct {
		AppName, Title, Locale, CSRF string
		Assets                       assetLinks
		Demo                         demoView
		Flash                        flashView
		Errors                       errorsView
		Old                          oldView
	}
	loginPage struct {
		page
		DemoLoginAvailable      bool
		DemoEmail, DemoPassword string
	}
	offlinePage struct{ page }
	errorPage   struct {
		Code           int
		Title, Message string
	}
	healthPage struct {
		AppName    string
		Exception  bool
		RenderedMs int64
	}
)

func (assetLinks) URL(p string) string   { return "/assets/0123456789abcdef/" + p }
func (e errorsView) Has(key string) bool { return len(e[key]) > 0 }
func (e errorsView) Any() bool           { return len(e) > 0 }
func (o oldView) Has(key string) bool    { _, ok := o[key]; return ok }
func (o oldView) Get(key string) string  { return o[key] }
func (o oldView) Truthy(key string) bool { v := o[key]; return v != "" && v != "0" }

func (o oldView) String(key string) string { return o[key] }

func (e errorsView) First(key string) string {
	if v := e[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

func TestTemplates_ParseWithStubs(t *testing.T) {
	pages := load(t)
	for _, name := range []string{"auth/login", "offline", "health-up", "errors/minimal", "errors/fallback",
		"errors/401", "errors/402", "errors/403", "errors/404", "errors/419", "errors/429", "errors/500", "errors/503"} {
		if _, ok := pages[name]; !ok {
			t.Errorf("no page %s", name)
		}
	}

	p := page{AppName: "Klog", Locale: "en", CSRF: "tok<en>", Demo: demoView{On: true},
		Errors: errorsView{"email": {"The email field is required.", "second"}},
		Old:    oldView{"email": `a"b@example.test`, "remember": "1"}}
	login := execute(t, pages, "auth/login", loginPage{page: p, DemoLoginAvailable: true, DemoEmail: "demo@example.test", DemoPassword: "pw"})
	for _, want := range []string{
		"<title>Log in - Klog</title>",
		`<input type="hidden" name="_token" value="tok&lt;en&gt;" autocomplete="off">`,
		`<link rel="stylesheet" href="/assets/0123456789abcdef/css/app.css">`,
		`<script type="module" src="/assets/0123456789abcdef/js/app.js"></script>`,
		`value="a&#34;b@example.test"`,
		`<span class="form-error">The email field is required.</span>`,
		"Demo instance · resets regularly · not real data",
		"<code>demo@example.test</code>",
		"checked",
	} {
		if !strings.Contains(login, want) {
			t.Errorf("login page lacks %q", want)
		}
	}
	if !strings.HasPrefix(login, "<!doctype html>\n") {
		t.Errorf("login page starts with %.40q", login)
	}

	plain := execute(t, pages, "auth/login", loginPage{page: page{AppName: "Klog", Old: oldView{"remember": "0"}}})
	if strings.Contains(plain, "checked") || strings.Contains(plain, "form-error") || strings.Contains(plain, "demo-banner") {
		t.Error("login page without old input, errors or demo mode shows them")
	}

	offline := execute(t, pages, "offline", offlinePage{page: p})
	for _, want := range []string{"<title>Offline</title>", `onclick="location.reload()"`, "Try Again"} {
		if !strings.Contains(offline, want) {
			t.Errorf("offline page lacks %q", want)
		}
	}

	up := execute(t, pages, "health-up", healthPage{AppName: "Klog", RenderedMs: 7})
	if !strings.Contains(up, "Application up") || !strings.Contains(up, "Response rendered in 7ms.") {
		t.Errorf("health page: %s", up)
	}
	down := execute(t, pages, "health-up", healthPage{AppName: "Klog", Exception: true})
	if !strings.Contains(down, "status-down") || !strings.Contains(down, "Application experiencing problems") {
		t.Errorf("health page with an exception: %s", down)
	}
}

// symfonyStatusText is Symfony's Response::$statusTexts for the statuses
// that have no Laravel error view and get Symfony's fallback page
// (net/http's texts differ: 413 is "Request Entity Too Large" there).
var symfonyStatusText = map[int]string{400: "Bad Request", 405: "Method Not Allowed", 413: "Content Too Large"}

// Every HTML error page of http_errors.json, rendered from ErrorPage's
// fields: the per-status view when there is one, else the fallback page.
// The message is what the JSON twin of the case reports, as Laravel's 403
// view prints the exception message.
func TestErrorTemplates_SameAsPHP(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "http_errors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Data struct {
			Cases []struct {
				Name   string
				Status int
				Body   string
			}
		}
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	messages := map[string]string{}
	for _, c := range golden.Data.Cases {
		if base, ok := strings.CutSuffix(c.Name, " (json)"); ok {
			var m struct{ Message string }
			json.Unmarshal([]byte(c.Body), &m)
			messages[base] = m.Message
		}
	}

	pages := load(t)
	checked := map[int]bool{}
	for _, c := range golden.Data.Cases {
		base, ok := strings.CutSuffix(c.Name, " (html)")
		if !ok || c.Status < 400 {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			name := "errors/" + itoa(c.Status)
			data := errorPage{Code: c.Status, Message: messages[base]}
			if _, ok := pages[name]; !ok {
				name = "errors/fallback"
				data.Title = symfonyStatusText[c.Status]
				if data.Title == "" {
					t.Fatalf("no status text for %d", c.Status)
				}
			}
			if got := execute(t, pages, name, data); got != c.Body {
				t.Errorf("%s differs from PHP\n got: %q\nwant: %q", name, got, c.Body)
			}
		})
		checked[c.Status] = true
	}
	for _, status := range []int{400, 401, 402, 403, 404, 405, 413, 419, 429, 500, 503} {
		if !checked[status] {
			t.Errorf("http_errors.json has no HTML case for %d", status)
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
