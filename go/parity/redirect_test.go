package parity

import (
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// Ports of tests/Feature/RedirectBackTest.php against a running app (D22,
// DropForeignReferer): back() after a failed form uses a same-origin
// Referer, drops any other for the session's previous URL, and without
// either goes to the root. The PHP tests register a test route; here the
// failed form is the login form, the one form a guest can fail, and the
// previous URL is the login page, which a browser loads for its token.

// failBack loads the login page in a new browser and posts a failing login
// with this Referer ("" for none) and Host ("" for the instance's).
func failBack(t *testing.T, app *harness.Instance, referer, host string) *harness.Response {
	t.Helper()
	c := app.NewClient(t)
	header := map[string]string{"Host": host}
	if referer != "" {
		header["Referer"] = referer
	}
	return send(t, app, c, call{method: "POST", path: "/login", header: header, form: failedLogin(c.Token("/login"))})
}

// wantBackTo accepts the Referer itself, as Laravel sends it, or its path
// and query, as Go sends a redirect (allowlist location-absolute).
func wantBackTo(t *testing.T, r *harness.Response, referer string) {
	t.Helper()
	u, err := url.Parse(referer)
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != 302 || (r.Header.Get("Location") != referer && r.Location() != u.RequestURI()) {
		t.Fatalf("got %d Location %q, want 302 to %q", r.Status, r.Header.Get("Location"), referer)
	}
}

func redirectApp(t *testing.T) (*harness.Instance, string) {
	t.Helper()
	harness.GoFrom(t, 3)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	return app, instanceHost(t, app)
}

func TestRedirectBack_RedirectBack_GoesToASameOriginReferer(t *testing.T) {
	app, host := redirectApp(t)
	t.Run("path and query", func(t *testing.T) {
		referer := "http://" + host + "/settings?tab=account"
		wantBackTo(t, failBack(t, app, referer, ""), referer)
	})
	// A Host without a port is port 80, so the Referer may name it.
	t.Run("explicit default port", func(t *testing.T) {
		referer := "http://127.0.0.1:80/settings"
		wantBackTo(t, failBack(t, app, referer, "127.0.0.1"), referer)
	})
	t.Run("upper-case scheme and host", func(t *testing.T) {
		r := failBack(t, app, "HTTP://"+host+"/settings", "")
		if r.Status != 302 || r.Location() != "/settings" {
			t.Fatalf("got %d Location %q, want 302 to /settings", r.Status, r.Header.Get("Location"))
		}
	})
}

func TestRedirectBack_RedirectBack_GoesToTheSessionPreviousURLWhenTheRefererIsNotSameOrigin(t *testing.T) {
	app, host := redirectApp(t)
	for _, tc := range []struct{ name, referer string }{
		{"another host", "http://evil.example/settings"},
		{"another scheme", "https://" + host + "/settings"},
		{"another port", "http://127.0.0.1:1/settings"},
		{"a host that starts with the same name", "http://127.0.0.1.evil.example/settings"},
		{"protocol-relative", "//evil.example/settings"},
		{"a relative path", "/settings"},
		{"userinfo", "http://user@" + host + "/settings"},
		{"a backslash before the userinfo", `http://evil.example\@` + host + "/settings"},
		{"another scheme with the same host", "ftp://" + host + "/settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRedirect(t, failBack(t, app, tc.referer, ""), "/login")
		})
	}
}

func TestRedirectBack_RedirectBack_GoesToTheSessionPreviousURLWithoutAReferer(t *testing.T) {
	app, _ := redirectApp(t)
	wantRedirect(t, failBack(t, app, "", ""), "/login")
}

func TestRedirectBack_RedirectBack_GoesToTheRootWithoutASameOriginRefererOrAPreviousURL(t *testing.T) {
	app, _ := redirectApp(t)
	c := app.NewClient(t)
	// An XHR GET stores no previous URL (StartSession::storeCurrentUrl).
	page := send(t, app, c, call{method: "GET", path: "/login", header: map[string]string{"X-Requested-With": "XMLHttpRequest"}})
	wantStatus(t, page, 200)
	r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(page.Token(t)),
		header: map[string]string{"Referer": "http://evil.example/settings"}})
	wantRedirect(t, r, "/")
}

func TestRedirectBack_RedirectBack_SendsAFailedFormBackToASameOriginRefererOnly(t *testing.T) {
	app, host := redirectApp(t)

	c := app.NewClient(t)
	r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(c.Token("/login")),
		header: map[string]string{"Referer": "http://" + host + "/login?again=1"}})
	wantBackTo(t, r, "http://"+host+"/login?again=1")
	wantText(t, c.Follow(r), "The email field must be a valid email address.")

	c = app.NewClient(t)
	page := send(t, app, c, call{method: "GET", path: "/login", header: map[string]string{"X-Requested-With": "XMLHttpRequest"}})
	r = send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(page.Token(t)),
		header: map[string]string{"Referer": "http://evil.example/login"}})
	wantRedirect(t, r, "/")
}

// The session's previous URL is fullUrl(), whose query string Symfony's
// normalizeQueryString rebuilds: HeaderUtils::parseQuery keeps the
// top-level names parse_str would mangle (a.b stays apart from a_b), ksort
// orders the keys (numeric strings as numbers), and http_build_query writes
// them RFC 3986. A failed form without a Referer goes back to it.
func TestRedirectBack_PreviousURLKeepsQueryNames(t *testing.T) {
	app, _ := redirectApp(t)
	for _, tc := range []struct{ query, want string }{
		{"a.b=1", "a.b=1"},
		{"a+b=1", "a%20b=1"},
		{"a.b[c]=1", "a.b%5Bc%5D=1"},
		{"a.b[]=1&a.b[]=2", "a.b%5B0%5D=1&a.b%5B1%5D=2"},
		{"a[b.c=1", "a%5Bb_c=1"},
		{"a.[b=1", "a.%5Bb=1"},
		{"a[b][c.d=1", "a%5Bb%5D=1"},
		{"a_b=2&a.b=1", "a.b=1&a_b=2"},
		{"+lead.x=1", "lead.x=1"},
		{"%5Ba%5D=1&x=1", "x=1"},
		{"a%00b.c=1&d=2", "a=1&d=2"},
		{"%E2%82%AC.x=1", "%E2%82%AC.x=1"},
		{"10.5=x&9=y", "9=y&10.5=x"},
		{"b=1&1e3=x&a=2&5=y", "5=y&1e3=x&a=2&b=1"},
		{"1=y&01=x", "1=y&01=x"},
		{"1%0A=a&2=b", "1%0A=a&2=b"},
		{"x=1&-5=2&3=4", "-5=2&3=4&x=1"},
		{"9223372036854775808=a&1=b", "1=b&9223372036854775808=a"},
		{"9223372036854775809=b&9223372036854775808=a&1e30=c", "9223372036854775808=a&9223372036854775809=b&1e30=c"},
		{"1.=a&0=b&1e=c&0x1=d", "0=b&0x1=d&1.=a&1e=c"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			c := app.NewClient(t)
			page := c.Get("/login?" + tc.query)
			wantStatus(t, page, 200)
			r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(page.Token(t))})
			wantRedirect(t, r, "/login?"+tc.want)
		})
	}
}

// parse_url keeps an IPv6 literal's brackets in the host, and so does
// Symfony's getHost, so a Referer naming a bracketed Host header is same
// origin. The connection still goes to the instance; only the Host header
// names the IPv6 address.
func TestRedirectBack_IPv6HostKeepsItsBrackets(t *testing.T) {
	app, host := redirectApp(t)
	port := host[strings.LastIndexByte(host, ':')+1:]
	for _, tc := range []struct{ name, host, referer string }{
		{"with a port", "[::1]:" + port, "http://[::1]:" + port + "/settings?tab=account"},
		{"without a port", "[::1]", "http://[::1]/settings"},
		{"explicit default port", "[::1]", "http://[::1]:80/settings"},
		{"upper-case hex digits", "[FE80::1]:" + port, "http://[fe80::1]:" + port + "/settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantBackTo(t, failBack(t, app, tc.referer, tc.host), tc.referer)
		})
	}
	for _, tc := range []struct{ name, host, referer string }{
		{"another address", "[::1]:" + port, "http://[::2]:" + port + "/settings"},
		{"another port", "[::1]:" + port, "http://[::1]:1/settings"},
		{"the bare address", "[::1]:" + port, "http://::1:" + port + "/settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantRedirect(t, failBack(t, app, tc.referer, tc.host), "/login")
		})
	}
}
