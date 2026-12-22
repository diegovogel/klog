package parity

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// Demo mode (config/klog.php's is_demo), on instances that start holding the
// seeded demo: demo:reset on PHP, the reset at start on Go.

const (
	demoBanner  = "Demo instance · resets regularly · not real data"
	demoBlocked = "This action is disabled in the demo."
)

// The demo account of config/klog.php's defaults.
const (
	demoEmail    = "demo@example.com"
	demoPassword = "demo1234"
)

func demoSignIn(t *testing.T, app *harness.Instance) *harness.Client {
	t.Helper()
	c := app.NewClient(t)
	login := c.Get("/login")
	wantText(t, login, demoBanner)
	wantText(t, login, "Enter demo")
	wantRedirect(t, c.Post("/demo/login", url.Values{"_token": {login.Token(t)}}), "/")
	return c
}

// feedDateRE is a memory card's date, which moves with the day of the reset.
var feedDateRE = regexp.MustCompile(`\b(Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) \d{1,2}, \d{4}\b`)

// The demo account's feed reads as PHP's does after its reset.
func TestDemo_SeededFeed(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	app := harness.New(t, harness.Options{Demo: true})
	php := harness.New(t, harness.Options{Demo: true, Target: harness.TargetPHP})
	c, pc := demoSignIn(t, app), demoSignIn(t, php)
	for _, page := range []string{"/", "/?page=2"} {
		got, want := c.Get(page), pc.Get(page)
		wantStatus(t, got, http.StatusOK)
		wantStatus(t, want, http.StatusOK)
		wantText(t, got, demoBanner)
		if g, w := feedDateRE.ReplaceAllString(got.Text(), "DATE"), feedDateRE.ReplaceAllString(want.Text(), "DATE"); g != w {
			t.Errorf("%s:\n got %s\nwant %s", page, g, w)
		}
	}
	wantText(t, c.Get("/"), "Sam Rivera")
}

// Every write of the settings page is refused: the demo password is public.
func TestDemo_BlockedSettingsWrites(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	// The database queue keeps a job PHP would queue from running.
	app := harness.New(t, harness.Options{Demo: true, Env: map[string]string{"QUEUE_CONNECTION": "database"}})
	c := demoSignIn(t, app)
	c.AllowShellRoutes()
	other := app.SQL("SELECT id FROM users WHERE email = 'alex@example.com'")
	const state = `SELECT (SELECT group_concat(name || email || password || role || coalesce(deactivated_at, '-') ||
		coalesce(two_factor_method, '-'), '|') FROM users) || '#' || (SELECT group_concat(key || '=' || value, '|') FROM app_settings)
		|| '#' || (SELECT count(*) FROM user_invites) || '#' || (SELECT count(*) FROM jobs)`
	before := app.SQL(state)
	for _, k := range []struct {
		method, path string
		form         url.Values
	}{
		{"PATCH", "/settings/account", url.Values{"name": {"X"}, "email": {"x@example.test"}}},
		{"PATCH", "/settings/password", url.Values{"current_password": {demoPassword}, "password": {"hijacked-password"},
			"password_confirmation": {"hijacked-password"}}},
		{"POST", "/settings/log-out-other-devices", url.Values{"password": {demoPassword}}},
		{"POST", "/settings/two-factor/enable", url.Values{"method": {"email"}, "password": {demoPassword}}},
		{"POST", "/settings/two-factor/disable", url.Values{"password": {demoPassword}}},
		{"POST", "/settings/two-factor/recovery-codes", url.Values{"password": {demoPassword}}},
		{"POST", "/settings/two-factor/authenticator/confirm", url.Values{"code": {"123456"}}},
		{"PATCH", "/settings/maintainer-email", url.Values{"maintainer_email": {"x@example.test"}}},
		{"PATCH", "/settings/two-factor-expiration", url.Values{"remember_days": {"7"}}},
		{"PATCH", "/settings/screenshots", url.Values{"enabled": {"1"}}},
		{"POST", "/settings/screenshots/install", url.Values{}},
		{"POST", "/settings/users/invite", url.Values{"name": {"New"}, "email": {"new@example.test"}, "role": {"member"}}},
		{"POST", "/settings/users/" + other + "/resend-invite", url.Values{}},
		{"PATCH", "/settings/users/" + other + "/role", url.Values{"role": {"admin"}}},
		{"POST", "/settings/users/" + other + "/deactivate", url.Values{}},
		{"POST", "/settings/users/" + other + "/reactivate", url.Values{}},
	} {
		wantRedirect(t, c.Submit("/settings", k.method, k.path, k.form), "/settings")
		wantText(t, c.Get("/settings"), demoBlocked)
	}
	if after := app.SQL(state); after != before {
		t.Errorf("changed:\n%s\n%s", before, after)
	}
}

// The demo's own upload cap, 25 MB, on both ways of uploading.
func TestDemo_UploadCap(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	app := harness.New(t, harness.Options{Demo: true})
	c := demoSignIn(t, app)
	before := app.SQL("SELECT count(*) FROM memories")
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	photo := func(size int) []harness.File {
		data := append(tinyPNG(t), make([]byte, size)...)
		return []harness.File{{Field: "media[]", Name: "photo.png", ContentType: "image/png", Data: data}}
	}
	form := url.Values{"title": {"Capped"}, "memory_date": {yesterday}}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, photo(25<<20)), "/memories/create")
	wantText(t, c.Get("/memories/create"), "Each file must be 25 MB or smaller.")
	if got := app.SQL("SELECT count(*) FROM memories"); got != before {
		t.Errorf("%s memories, had %s", got, before)
	}
	wantRedirect(t, c.SubmitMultipart("/memories/create", "/memories", form, photo(5<<20)), "/")
	if got := app.SQL("SELECT count(*) FROM memories WHERE title = 'Capped'"); got != "1" {
		t.Errorf("%s memories stored", got)
	}

	u := newUploader(t, app, "cam@example.test")
	wantJSON(t, u.init(map[string]any{"original_filename": "a.png", "mime_type": "image/png", "total_size": 25<<20 + 1, "total_chunks": 13}),
		http.StatusUnprocessableEntity, "",
		`{"message":"Each file must be 25 MB or smaller.","errors":{"total_size":["Each file must be 25 MB or smaller."]}}`)
}

// demo-writes: 30 a minute for an address, whoever is signed in.
func TestDemo_WriteThrottle(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	app := harness.New(t, harness.Options{Demo: true})
	u := newUploader(t, app, "cam@example.test")
	for i := 1; i <= 30; i++ {
		r := u.init(nil)
		wantStatus(t, r, http.StatusUnprocessableEntity)
		got := r.Header.Get("X-RateLimit-Limit") + " " + r.Header.Get("X-RateLimit-Remaining")
		if want := fmt.Sprintf("30 %d", 30-i); got != want {
			t.Fatalf("request %d: limit and remaining %q, want %q", i, got, want)
		}
	}
	r := u.init(nil)
	wantStatus(t, r, http.StatusTooManyRequests)
	if r.Header.Get("X-RateLimit-Limit") != "30" || r.Header.Get("X-RateLimit-Remaining") != "0" ||
		r.Header.Get("Retry-After") == "" || r.Header.Get("X-RateLimit-Reset") == "" {
		t.Errorf("429 headers %v", r.Header)
	}
}

// TestDemo_Matrix is the route matrix of a demo instance.
func TestDemo_Matrix(t *testing.T) {
	harness.GoFrom(t, 10)
	t.Parallel()
	matrixAgainst(t, demoMatrixFile, true)
}
