package parity

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// Web clippings (phase 8): GET /url-check and clippings:fetch-content. Both
// apps refuse loopback, so no case here can fetch a page (netguard's and
// clippings' own tests do that); every host is an address or localhost, and
// none causes a lookup or a request outside this machine.

const unreachable = `{"ok":false,"status":0,"reason":"unreachable"}`

func urlCheck(t *testing.T, app *harness.Instance, c *harness.Client, query, accept string) *harness.Response {
	t.Helper()
	return send(t, app, c, call{method: http.MethodGet, path: "/url-check" + query,
		header: map[string]string{"Accept": accept, "Referer": app.BaseURL + "/memories/create"}})
}

func TestClippings_URLCheckRefusesWhatIsNotPublic(t *testing.T) {
	harness.GoFrom(t, 8)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	for _, u := range []string{
		"http://127.0.0.1/", "http://10.0.0.1/", "http://192.168.1.1/", "https://172.16.0.1/",
		"http://169.254.169.254/latest/meta-data/", "http://[::1]/", "http://[::ffff:127.0.0.1]/",
		"http://localhost/", "http://LOCALHOST./", "http://2130706433/", "http://127.1/", "http://0x7f000001/",
		"http://127.0.0.1./", "http://127.0.0.1:99999/", "http://user:pw@127.0.0.1/",
	} {
		r := urlCheck(t, app, c, "?url="+url.QueryEscape(u), acceptJSON)
		if r.Status != http.StatusOK || r.Body != unreachable || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			t.Errorf("%s: %d %q %.200s", u, r.Status, r.Header.Get("Content-Type"), r.Body)
		}
	}
}

func TestClippings_URLCheckValidation(t *testing.T) {
	harness.GoFrom(t, 8)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	c, _ := signedIn(t, app)
	long := "http://127.0.0.1/" + strings.Repeat("a", 2049-len("http://127.0.0.1/"))
	for _, tc := range []struct{ name, query, message string }{
		{"missing", "", "The url field is required."},
		{"empty", "?url=", "The url field is required."},
		{"ftp", "?url=ftp://127.0.0.1/", "The url field must be a valid URL."},
		{"no scheme", "?url=google.com", "The url field must be a valid URL."},
		{"too long", "?url=" + url.QueryEscape(long), "The url field must not be greater than 2048 characters."},
		{"a list", "?url[]=x", "The url field must be a valid URL."},
	} {
		wantJSON(t, urlCheck(t, app, c, tc.query, acceptJSON), http.StatusUnprocessableEntity, "",
			fmt.Sprintf(`{"message":%q,"errors":{"url":[%q]}}`, tc.message, tc.message))
		wantRedirect(t, urlCheck(t, app, c, tc.query, acceptHTML), "/memories/create")
	}
	// 2048 characters pass the rule.
	r := urlCheck(t, app, c, "?url="+url.QueryEscape(long[:2048]), acceptJSON)
	if r.Status != http.StatusOK || r.Body != unreachable {
		t.Errorf("2048 characters: %d %.200s", r.Status, r.Body)
	}
}

// The route is for signed-in users and allows 30 requests a minute, counted
// with every other unnamed throttle of the user (D8): two-factor/resend
// allows 5.
func TestClippings_URLCheckGuestsAndThrottle(t *testing.T) {
	harness.GoFrom(t, 8)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	guest := app.NewClient(t)
	wantRedirect(t, urlCheck(t, app, guest, "?url=http://127.0.0.1/", acceptHTML), "/login")
	wantJSON(t, urlCheck(t, app, guest, "?url=http://127.0.0.1/", acceptJSON), http.StatusUnauthorized, "",
		`{"message":"Unauthenticated."}`)

	c, _ := signedIn(t, app)
	token := c.Token("/memories/create")
	check := func(n int, remaining int) {
		t.Helper()
		r := urlCheck(t, app, c, "?url=http://127.0.0.1/", acceptJSON)
		if r.Status != http.StatusOK || r.Header.Get("X-RateLimit-Limit") != "30" ||
			r.Header.Get("X-RateLimit-Remaining") != strconv.Itoa(remaining) {
			t.Errorf("request %d: %d, limit %q, remaining %q", n, r.Status,
				r.Header.Get("X-RateLimit-Limit"), r.Header.Get("X-RateLimit-Remaining"))
		}
	}
	for n := 1; n <= 6; n++ {
		check(n, 30-n)
	}
	wantStatus(t, send(t, app, c, call{method: http.MethodPost, path: "/two-factor/resend",
		form: url.Values{"_token": {token}}}), http.StatusTooManyRequests)
	for n := 7; n <= 30; n++ {
		check(n, 30-n)
	}
	r := urlCheck(t, app, c, "?url=http://127.0.0.1/", acceptJSON)
	wantStatus(t, r, http.StatusTooManyRequests)
	if r.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After on the 31st request")
	}
}

func TestClippings_URLCheckInDemoMode(t *testing.T) {
	harness.GoFrom(t, 8)
	t.Parallel()
	app := harness.New(t, harness.Options{Demo: true})
	c, _ := signedIn(t, app)
	r := urlCheck(t, app, c, "?url=http://127.0.0.1/", acceptJSON)
	if r.Status != http.StatusOK || r.Body != unreachable {
		t.Errorf("demo: %d %.200s", r.Status, r.Body)
	}
}

// clippings:fetch-content over clippings it refuses to fetch. The one in the
// trash, the one tried 14 times and the one with content, empty as it is, are
// left alone.
func TestClippings_FetchContent(t *testing.T) {
	harness.GoFrom(t, 8)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	uid := app.CreateUser(harness.User{Email: "ana@example.test"})
	memory := app.CreateMemory(harness.Memory{UserID: uid, Title: "Links"})

	const before = "2020-01-01 00:00:00"
	add := func(u, content string, attempts int, deleted string) {
		t.Helper()
		app.SQL(fmt.Sprintf(`INSERT INTO web_clippings (memory_id, url, content, fetch_attempts, screenshot_attempts, created_at, updated_at, deleted_at)
			VALUES (%d, '%s', %s, %d, 0, '%s', '%s', %s)`, memory, u, content, attempts, before, before, deleted))
	}
	add("http://127.0.0.1/a", "NULL", 0, "NULL")
	add("http://localhost/trashed", "NULL", 0, "'"+before+"'")
	add("http://localhost/b", "NULL", 3, "NULL")
	add("http://localhost/tired", "NULL", 14, "NULL")
	add("http://localhost/done", "''", 0, "NULL")
	add("not a url", "NULL", 0, "NULL")
	add("ftp://127.0.0.1/c", "NULL", 0, "NULL")
	add("http://2130706433/d", "NULL", 13, "NULL")

	const all = "http://127.0.0.1/a|http://localhost/b|not a url|ftp://127.0.0.1/c|http://2130706433/d"
	run := func(limit, urls string, remaining int) {
		t.Helper()
		args := []string{"clippings:fetch-content"}
		if limit != "" {
			args = append(args, limit)
		}
		list := strings.Split(urls, "|")
		want := fmt.Sprintf("Found %d web clipping(s) to fetch.\n", len(list))
		for _, u := range list {
			want += "  No content: " + u + "\n"
		}
		want += fmt.Sprintf("Fetched 0/%d clippings. %d failed.\n", len(list), len(list))
		if remaining > 0 {
			want += fmt.Sprintf("%d clipping(s) still need content.\n", remaining)
		}
		out, errOut, code := app.CommandInput("", args...)
		if code != 0 || out != want || errOut != "" {
			t.Errorf("%v: exit %d\n%s\nwant\n%s\nstderr:\n%s", args, code, out, want, errOut)
		}
	}
	rows := func(want string) {
		t.Helper()
		var got []string
		for _, r := range app.Rows("SELECT fetch_attempts, content, title, updated_at FROM web_clippings ORDER BY id") {
			got = append(got, fmt.Sprintf("%v %s %s %t", r["fetch_attempts"], str(r["content"]), str(r["title"]),
				str(r["updated_at"]) != before))
		}
		if s := strings.Join(got, ","); s != want {
			t.Errorf("rows:\n%s\nwant\n%s", s, want)
		}
	}

	run("--limit=1", "http://127.0.0.1/a", 5)
	rows("1   true,0   false,3   false,14   false,0   false,0   false,0   false,13   false")
	// (int) "abc" is 0, and 0 is no limit. The last attempt of 2130706433
	// is used up here.
	run("--limit=abc", all, 4)
	rows("2   true,0   false,4   true,14   false,0   false,1   true,1   true,14   true")
	const left = "http://127.0.0.1/a|http://localhost/b|not a url|ftp://127.0.0.1/c"
	run("--limit", left, 4)
	run("--limit=0", left, 4)
	run("--limit=-1", left, 4)
	run("", left, 4)
	rows("6   true,0   false,8   true,14   false,0   false,5   true,5   true,14   true")

	app.SQL("UPDATE web_clippings SET fetch_attempts = 14 WHERE content IS NULL")
	out, errOut, code := app.CommandInput("", "clippings:fetch-content")
	if code != 0 || out != "All web clippings already have content.\n" || errOut != "" {
		t.Errorf("nothing left: exit %d\n%s\nstderr:\n%s", code, out, errOut)
	}

	// A line is console markup, the URL in it included, and the first
	// warning registers a "warning" style.
	add("http://127.0.0.1/<warning>e<info>f", "NULL", 0, "NULL")
	out, errOut, code = app.CommandInput("", "clippings:fetch-content")
	want := "Found 1 web clipping(s) to fetch.\n  No content: http://127.0.0.1/ef\nFetched 0/1 clippings. 1 failed.\n1 clipping(s) still need content.\n"
	if code != 0 || out != want || errOut != "" {
		t.Errorf("markup in a URL: exit %d\n%s\nstderr:\n%s", code, out, errOut)
	}
}
