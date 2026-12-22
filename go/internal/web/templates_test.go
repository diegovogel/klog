package web_test

import (
	"html/template"
	"io/fs"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/sanitize"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web"
	"github.com/diegovogel/klog/internal/web/templates"
)

// pageModels are a zero and a full view model for every page (3.6). A
// page with no entry fails TestTemplates_ParseAll.
func pageModels(s *web.Server) map[string][2]any {
	var e validate.Errors
	e.Add("email", "The email field is required.")
	e.Add("password", "The password field is required.")
	var old validate.Input
	old.Set("email", validate.StringValue("a@example.test"))
	old.Set("remember", validate.StringValue("1"))
	page := web.Page{
		AppName: "Klog", Title: "Title", Locale: "en", CSRF: "token", Assets: s.Assets(),
		Demo:   web.DemoView{On: true},
		Flash:  web.FlashView{Status: "status", Success: "success", Error: "error"},
		Errors: web.NewErrorsView(e),
		Old:    web.NewOldView(old),
	}
	out := map[string][2]any{
		"auth/login":      {web.LoginPage{}, web.LoginPage{Page: page, DemoLoginAvailable: true, DemoEmail: "demo@example.test", DemoPassword: "pw"}},
		"offline":         {web.OfflinePage{}, web.OfflinePage{Page: page}},
		"health-up":       {web.HealthPage{}, web.HealthPage{AppName: "Klog", Exception: true, RenderedMs: 3}},
		"errors/fallback": {web.ErrorPage{}, web.ErrorPage{Code: 400, Title: "Bad Request", Message: "message"}},
	}
	out["auth/two-factor-challenge"] = [2]any{web.ChallengePage{}, web.ChallengePage{Page: page, Email: true, RememberDays: 30}}
	out["auth/accept-invite"] = [2]any{web.AcceptInvitePage{}, web.AcceptInvitePage{Page: page, Token: "tok", Email: "a@example.test", Name: "Ana"}}
	out["memory-feed"] = [2]any{web.FeedPage{}, feedModel(page, "Title", "<strong>kept</strong>", "https://example.test/a")}
	out["memories/create"] = [2]any{web.CreatePage{}, createModel(page, "Value")}
	out["search"] = [2]any{web.SearchPage{}, searchModel(page, "Value")}
	out["settings/index"] = [2]any{web.SettingsPage{}, settingsModel(page, "Value")}
	out["settings/two-factor-authenticator-setup"] = [2]any{web.AuthenticatorSetupPage{}, web.AuthenticatorSetupPage{
		Page: page, Secret: "SECRET", QR: web.QRView{Size: 29, Side: 240, Path: "M4 4h7v1h-7z"}}}
	for _, code := range []string{"401", "402", "403", "404", "419", "429", "500", "503", "minimal"} {
		out["errors/"+code] = [2]any{web.ErrorPage{}, web.ErrorPage{Code: 500, Title: "Title", Message: "message"}}
	}
	return out
}

// TestTemplates_ParseAll: every page loads and executes with a zero and a
// full view model (3.6).
func TestTemplates_ParseAll(t *testing.T) {
	s := server(t, testkit.New(t))
	v, err := web.NewViews(templates.FS, s.FuncMap())
	if err != nil {
		t.Fatal(err)
	}
	models := pageModels(s)
	err = fs.WalkDir(templates.FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".tmpl") || strings.HasPrefix(p, "components/") || strings.HasPrefix(p, "vendor/") ||
			strings.HasPrefix(p, "settings/partials/") {
			return err
		}
		name := strings.TrimSuffix(p, ".tmpl")
		if !v.Has(name) {
			t.Errorf("page %s was not loaded", p)
		}
		m, ok := models[name]
		if !ok {
			t.Errorf("page %s has no zero and full view model in pageModels", name)
			return nil
		}
		for i, data := range m {
			if _, err := v.Bytes(name, data); err != nil {
				t.Errorf("%s with the %s model: %v", name, []string{"zero", "full"}[i], err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"auth/login", "offline", "health-up", "errors/404", "errors/419", "errors/fallback"} {
		if !v.Has(want) {
			t.Errorf("no page %s", want)
		}
	}
}

const hostile = `<script>alert("x")</script>' onmouseover='x`

// feedModel is a feed page with one card that sets every field: text from
// text, stored content and clipping title from content (through the
// stored-content check, as the handler prints them), and a clipping at url.
func feedModel(page web.Page, text, content, url string) web.FeedPage {
	stored, _ := sanitize.StoredMemory(content)
	clipped, _ := sanitize.StoredClipping(content)
	media := []web.MediaView{{URL: "/media/" + text, MimeType: text}, {URL: "/media/p", Processing: true}, {URL: "/media/f", Failed: true}}
	card := web.CardView{
		ID: 7, Title: text, Types: text, HasContent: true, Content: stored,
		Clippings: []web.ClippingView{{
			Link: sanitize.Link(url, text), ScreenshotURL: "/media/" + text,
			HasContent: true, Content: clipped, DialogTitle: sanitize.Escape(text),
		}},
		Audio: media[:1], Images: media, Videos: media,
		DateISO: text, DateHuman: text, ShowAuthor: true, Author: text, Children: []string{text, text},
		Tags: text, HasTags: true, CSRF: text,
	}
	pagination := web.PaginationView{
		Show: true, HasSummary: true, First: 11, Last: 20, Total: 141, PrevURL: "/?page=1",
		Elements: []web.PageElement{
			{Pages: []web.PageLink{{N: 1, URL: "/?page=1"}, {N: 2, URL: "/?page=2", Current: true}}},
			{Dots: true},
			{Pages: []web.PageLink{{N: 15, URL: "/?page=15"}}},
		},
		HasMore: true, NextURL: "/?page=3",
	}
	return web.FeedPage{Page: page, Cards: []web.CardView{card}, Pagination: pagination}
}

// searchModel is a search page with every filter in use and one card.
func searchModel(page web.Page, text string) web.SearchPage {
	feed := feedModel(page, text, text, text)
	return web.SearchPage{
		Page: page, Query: text, Active: true, From: text, To: text, ShowAuthors: true, Total: 1,
		Types:    []web.SearchCheck{{Value: text, Checked: true}},
		Children: []web.ChildOption{{ID: 1, Name: text, Checked: true}},
		Authors:  []web.SearchAuthor{{ID: 1, Name: text, Selected: true}},
		Cards:    feed.Cards, Pagination: feed.Pagination,
	}
}

// settingsModel is a settings page with every section and field set to text,
// the admin sections in every state that shows something.
func settingsModel(page web.Page, text string) web.SettingsPage {
	return web.SettingsPage{
		Page:          page,
		Account:       web.AccountView{Name: text, Email: text, Errors: page.Errors},
		Password:      page.Errors,
		LogoutOthers:  page.Errors,
		TwoFactor:     web.TwoFactorView{Enabled: true, MethodLabel: text, CodesLeft: 2, CodesTotal: 8},
		RecoveryCodes: []string{text, text},
		AdminErrors:   []string{text},
		Admin: &web.AdminView{
			MaintainerValue: text, MaintainerFromEnv: true, RememberDays: text,
			Screenshots: web.ScreenshotsView{Enabled: true, InProgress: true, Failed: true, Stuck: true, ShowWarning: true, Message: text},
			Invite:      web.InviteView{Name: text, Email: text, SelectedRole: text, Errors: page.Errors},
			Users: []web.UserRow{
				{ID: 1, Name: text, Email: text, Role: "admin", Self: true},
				{ID: 2, Name: text, Email: text, Role: "member", Invited: true},
				{ID: 3, Name: text, Email: text, Role: "member", Deactivated: true},
			},
		},
	}
}

// createModel is a create page that sets every field to text.
func createModel(page web.Page, text string) web.CreatePage {
	return web.CreatePage{
		Page: page, TitleValue: text, DateValue: text, ContentValue: text, LatestDate: text,
		Children:    []web.ChildOption{{ID: 1, Name: text, Checked: true}, {ID: 2, Name: text}},
		NewChildren: []string{text},
		Tags:        []web.TagOption{{ID: 1, Name: text}},
		TagPills:    []web.TagOption{{ID: 1, Name: text}},
		NewTags:     []string{text},
		Upload: web.UploadView{
			Max: 20, MaxFileSize: 1024, ImageMaxDimension: 2048, ImageQuality: 85,
			InitURL: text, ChunkURL: text, CancelURL: text, URLCheckURL: text, Accept: text,
			Formats: []web.FormatGroup{{Type: text, Labels: text}, {Type: text, Labels: text, Last: true}},
		},
	}
}

func TestTemplates_EscapeEveryField(t *testing.T) {
	s := server(t, testkit.New(t))
	var e validate.Errors
	for _, k := range []string{"email", "password", "title", "memory_date", "content", "media", "media.0", "clippings", "clippings.0",
		"children", "children.0", "new_children.0", "tags", "tags.0", "new_tags.0"} {
		e.Add(k, hostile)
	}
	var old validate.Input
	old.Set("email", validate.StringValue(hostile))
	page := web.Page{
		AppName: hostile, Title: hostile, Locale: hostile, CSRF: hostile, Assets: s.Assets(),
		Demo:   web.DemoView{On: true},
		Flash:  web.FlashView{Status: hostile, Success: hostile, Error: hostile},
		Errors: web.NewErrorsView(e),
		Old:    web.NewOldView(old),
	}
	renders := map[string]any{
		"auth/login":                web.LoginPage{Page: page, DemoLoginAvailable: true, DemoEmail: hostile, DemoPassword: hostile},
		"auth/two-factor-challenge": web.ChallengePage{Page: page, Email: true, RememberDays: 30},
		"auth/accept-invite":        web.AcceptInvitePage{Page: page, Token: hostile, Email: hostile, Name: hostile},
		"offline":                   web.OfflinePage{Page: page},
		"health-up":                 web.HealthPage{AppName: hostile, Exception: true, RenderedMs: 3},
		"components/layouts/app":    page,
		"components/layouts/public": page,
		"components/demo-banner":    page,
		"components/layouts/assets": page,
		"errors/fallback":           web.ErrorPage{Code: 400, Title: hostile, Message: hostile},
	}
	settings := settingsModel(page, hostile)
	renders["settings/index"] = settings
	disabled := settings
	disabled.TwoFactor = web.TwoFactorView{}
	renders["settings/partials/two-factor"] = disabled
	renders["settings/two-factor-authenticator-setup"] = web.AuthenticatorSetupPage{
		Page: page, Secret: hostile, QR: web.QRView{Size: 29, Side: 240, Path: hostile}}
	feed := feedModel(page, hostile, hostile, hostile)
	renders["memory-feed"] = feed
	renders["components/memory-card"] = feed.Cards[0]
	renders["vendor/pagination/tailwind"] = feed.Pagination
	renders["search"] = searchModel(page, hostile)
	create := createModel(page, hostile)
	for _, name := range []string{"memories/create", "components/rich-editor", "components/media-upload", "components/media-capture",
		"components/web-clippings", "components/child-selector", "components/tag-input"} {
		renders[name] = create
	}
	for _, code := range []string{"401", "402", "403", "404", "419", "429", "500", "503"} {
		renders["errors/"+code] = web.ErrorPage{Code: 500, Title: hostile, Message: hostile}
	}
	for name, data := range renders {
		b, err := s.Render(name, data)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(string(b), "<script>alert") || strings.Contains(string(b), "' onmouseover='") {
			t.Errorf("%s prints a field unescaped", name)
		}
	}
}

// The challenge page names the method in its text and in its script, and
// offers a resend only for email (two-factor-challenge.blade.php).
func TestTemplates_ChallengePageFollowsTheMethod(t *testing.T) {
	s := server(t, testkit.New(t))
	page := web.Page{AppName: "Klog", Locale: "en", CSRF: "token", Assets: s.Assets(), Flash: web.FlashView{Status: "A new code has been sent to your email."}}
	for _, email := range []bool{true, false} {
		b, err := s.Render("auth/two-factor-challenge", web.ChallengePage{Page: page, Email: email, RememberDays: 14})
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		sentence, other := "A verification code has been sent to your email.", "Enter the code from your authenticator app."
		if !email {
			sentence, other = other, sentence
		}
		for _, want := range []string{
			"<title>Two-Factor Authentication - Klog</title>",
			"\n                        " + sentence + "\n",
			"Remember this device for 14 days",
			`<form method="POST"` + "\n" + `                  action="/two-factor/challenge"`,
			`<form method="POST" action="/logout" style="display: inline;">`,
			`<div class="alert alert--success">A new code has been sent to your email.</div>`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("email %v: no %q", email, want)
			}
		}
		if strings.Contains(got, other) {
			t.Errorf("email %v: the page also says %q", email, other)
		}
		if strings.Contains(got, `action="/two-factor/resend"`) != email {
			t.Errorf("email %v: resend form shown %v", email, !email)
		}
	}
}

// The name field prints an old value only when it is a string, and the
// user's name when there is no old value (D45).
func TestTemplates_AcceptInviteNameField(t *testing.T) {
	s := server(t, testkit.New(t))
	field := func(old validate.Input) string {
		b, err := s.Render("auth/accept-invite", web.AcceptInvitePage{
			Page:  web.Page{AppName: "Klog", Locale: "en", CSRF: "token", Assets: s.Assets(), Old: web.NewOldView(old)},
			Token: "a/b c", Email: "ana@example.test", Name: "Ana",
		})
		if err != nil {
			t.Fatal(err)
		}
		got := string(b)
		if !strings.Contains(got, `action="/invites/a/b%20c"`) || !strings.Contains(got, `value="ana@example.test" disabled readonly`) {
			t.Errorf("form action or email missing:\n%s", got)
		}
		_, rest, _ := strings.Cut(got, `id="invite-name"`)
		_, rest, _ = strings.Cut(rest, `value="`)
		v, _, _ := strings.Cut(rest, `"`)
		return v
	}
	var none, str, arr validate.Input
	str.Set("name", validate.StringValue("Ana B"))
	arr.Set("name", validate.Value{Kind: validate.KindMap})
	for _, c := range []struct {
		old  validate.Input
		want string
	}{{none, "Ana"}, {str, "Ana B"}, {arr, ""}} {
		if got := field(c.old); got != c.want {
			t.Errorf("name field %q, want %q", got, c.want)
		}
	}
}

var rawTypes = []reflect.Type{
	reflect.TypeFor[template.HTML](), reflect.TypeFor[template.HTMLAttr](), reflect.TypeFor[template.JS](),
	reflect.TypeFor[template.JSStr](), reflect.TypeFor[template.CSS](), reflect.TypeFor[template.URL](),
	reflect.TypeFor[template.Srcset](),
}

func TestViewModels_NoRawHTMLFields(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(path string, ty reflect.Type)
	walk = func(path string, ty reflect.Type) {
		if seen[ty] {
			return
		}
		seen[ty] = true
		if slices.Contains(rawTypes, ty) {
			t.Errorf("%s is %s: trusted markup is only sanitize.HTML", path, ty)
			return
		}
		switch ty.Kind() {
		case reflect.Struct:
			for f := range ty.Fields() {
				walk(path+"."+f.Name, f.Type)
			}
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			walk(path+"[]", ty.Elem())
		}
	}
	for _, v := range []any{web.Page{}, web.LoginPage{}, web.ChallengePage{}, web.AcceptInvitePage{}, web.OfflinePage{}, web.ErrorPage{}, web.HealthPage{},
		web.FeedPage{}, web.CardView{}, web.ClippingView{}, web.MediaView{}, web.PaginationView{}, web.CreatePage{}, web.SearchPage{},
		web.SettingsPage{}, web.AuthenticatorSetupPage{}} {
		ty := reflect.TypeOf(v)
		walk(ty.Name(), ty)
	}
}

func TestTemplateFuncs_MatchContract(t *testing.T) {
	s := server(t, testkit.New(t))
	got, want := s.FuncMap(), templates.Funcs()
	if !slices.Equal(slices.Sorted(mapsKeys(got)), slices.Sorted(mapsKeys(want))) {
		t.Fatalf("keys %v, contract %v", slices.Sorted(mapsKeys(got)), slices.Sorted(mapsKeys(want)))
	}
	for k := range want {
		if g, w := reflect.TypeOf(got[k]), reflect.TypeOf(want[k]); g != w {
			t.Errorf("%s is %v, contract %v", k, g, w)
		}
	}
}

func mapsKeys(m template.FuncMap) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func TestTemplateFuncs_Behavior(t *testing.T) {
	s := server(t, testkit.New(t))
	f := s.FuncMap()
	route := f["route"].(func(string, ...any) (string, error))
	if p, err := route("settings.users.role.update", 7); err != nil || p != "/settings/users/7/role" {
		t.Errorf("route: %q %v", p, err)
	}
	// Parameters are encoded as Laravel's route() leaves them (checked
	// against route('invites.show', ..., false) in PHP).
	if p, err := route("invites.show", "a b/c$&+:=@~é%?#!*|;,\"'<"); err != nil || p != "/invites/a%20b/c%24&+:=@~%C3%A9%25%3F%23!*|;,%22%27%3C" {
		t.Errorf("route with an encoded parameter: %q %v", p, err)
	}
	if _, err := route("nope"); err == nil {
		t.Error("an unknown route name renders")
	}
	if _, err := route("settings.users.role.update"); err == nil {
		t.Error("a missing parameter renders")
	}
	var in validate.Input
	in.Set("remember", validate.Value{Kind: validate.KindBool, Bool: true})
	in.Set("email", validate.StringValue("a@b.c"))
	old := web.NewOldView(in)
	oldFn := f["old"].(func(any, string, ...string) string)
	if oldFn(old, "remember") != "1" || oldFn(old, "email") != "a@b.c" || oldFn(old, "missing", "dflt") != "dflt" {
		t.Error("old")
	}
	if f["plural"].(func(string, int) string)("memory", 2) != "memories" || f["plural"].(func(string, int) string)("tag", 1) != "tag" {
		t.Error("plural")
	}
	if f["ucfirst"].(func(string) string)("élan") != "élan" || f["ucfirst"].(func(string) string)("abc") != "Abc" {
		t.Error("ucfirst")
	}
}

func TestExpectsJSON_SameAsPHP(t *testing.T) {
	var g struct {
		Cases []struct {
			Headers     map[string]string
			ExpectsJSON bool `json:"expects_json"`
			WantsJSON   bool `json:"wants_json"`
		}
	}
	golden(t, "expects_json.json", &g)
	if len(g.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range g.Cases {
		r := httptest.NewRequest("GET", "/", nil)
		for k, v := range c.Headers {
			r.Header.Set(k, v)
		}
		if got := web.ExpectsJSON(r); got != c.ExpectsJSON {
			t.Errorf("%q: expectsJson %v, PHP %v", c.Headers, got, c.ExpectsJSON)
		}
		if got := web.WantsJSON(r); got != c.WantsJSON {
			t.Errorf("%q: wantsJson %v, PHP %v", c.Headers, got, c.WantsJSON)
		}
	}
}
