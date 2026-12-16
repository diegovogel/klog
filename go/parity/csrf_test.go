package parity

import (
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// Ports of tests/Feature/CsrfTest.php against a running app (D33): the
// header check of Go's CrossOriginProtection, then Laravel's token check
// from _token or X-CSRF-TOKEN only. A failed login that passes CSRF is a
// redirect back; a refused one is 419. APP_URL and KLOG_URL are
// http://127.0.0.1, without the instance's port, so in the PHP tests'
// terms "localhost" is http://127.0.0.1 here, and an Origin equal to the
// instance's own origin passes by the Host check.

// csrfLogin loads the login page for a session and its token, then posts a
// failing login with the given headers.
func csrfLogin(t *testing.T, app *harness.Instance, header map[string]string) *harness.Response {
	t.Helper()
	c := app.NewClient(t)
	return send(t, app, c, call{method: "POST", path: "/login", header: header, form: failedLogin(c.Token("/login"))})
}

// csrfApp starts an instance for one CSRF test.
func csrfApp(t *testing.T) *harness.Instance {
	t.Helper()
	harness.GoFrom(t, 3)
	t.Parallel()
	return harness.New(t, harness.Options{})
}

func instanceHost(t *testing.T, app *harness.Instance) string {
	t.Helper()
	u, err := url.Parse(app.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func TestCsrf_CSRF_SecFetchSite_PassesSameOriginAndNone(t *testing.T) {
	app := csrfApp(t)
	for _, site := range []string{"same-origin", "none"} {
		t.Run("('"+site+"')", func(t *testing.T) {
			wantRedirect(t, csrfLogin(t, app, map[string]string{"Sec-Fetch-Site": site, "Origin": "http://evil.example"}), "/login")
		})
	}
}

func TestCsrf_CSRF_SecFetchSite_RefusesAnyOtherValueEvenWithAValidToken(t *testing.T) {
	app := csrfApp(t)
	for _, site := range []string{"cross-site", "same-site", "SAME-ORIGIN", "unknown"} {
		t.Run("('"+site+"')", func(t *testing.T) {
			wantStatus(t, csrfLogin(t, app, map[string]string{"Sec-Fetch-Site": site}), 419)
		})
	}
}

func TestCsrf_CSRF_SecFetchSite_PassesACrossSiteRequestWhoseOriginIsExactlyAPPURL(t *testing.T) {
	app := csrfApp(t)
	r := csrfLogin(t, app, map[string]string{"Host": "klog.example", "Sec-Fetch-Site": "cross-site", "Origin": "http://127.0.0.1"})
	wantStatus(t, r, 302)
}

func TestCsrf_CSRF_SecFetchSite_RefusesACrossSiteRequestWhoseOriginOnlyMatchesTheHost(t *testing.T) {
	app := csrfApp(t)
	r := csrfLogin(t, app, map[string]string{"Host": "klog.example", "Sec-Fetch-Site": "cross-site", "Origin": "http://klog.example"})
	wantStatus(t, r, 419)
}

// The PHP test checks the JSON message; the page and the JSON body are
// both compared with http_errors.json here.
func TestCsrf_CSRF_SecFetchSite_AnswersJSONWithTheCSRFMessage(t *testing.T) {
	app := csrfApp(t)
	golden := errorGolden(t)
	for variant, accept := range map[string]string{"html": acceptHTML, "json": acceptJSON} {
		r := csrfLogin(t, app, map[string]string{"Sec-Fetch-Site": "cross-site", "Accept": accept})
		wantGoldenError(t, golden, "419 missing token ("+variant+")", r)
	}
}

func TestCsrf_CSRF_OriginWithoutSecFetchSite_PassesAnOriginWhoseHostIsTheHostHeader(t *testing.T) {
	app := csrfApp(t)
	for _, tc := range []struct{ name, host, origin string }{
		{"Host and APP_URL", "", app.BaseURL},
		{"Host only", "klog.example", "http://klog.example"},
		{"Host with another scheme, as Go compares hosts only", "", "https://" + instanceHost(t, app)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantStatus(t, csrfLogin(t, app, map[string]string{"Host": tc.host, "Origin": tc.origin}), 302)
		})
	}
}

func TestCsrf_CSRF_OriginWithoutSecFetchSite_PassesAnOriginThatIsExactlyAPPURLOnAnotherHost(t *testing.T) {
	app := csrfApp(t)
	wantStatus(t, csrfLogin(t, app, map[string]string{"Host": "klog.example", "Origin": "http://127.0.0.1"}), 302)
}

func TestCsrf_CSRF_OriginWithoutSecFetchSite_RefusesAnyOtherOriginEvenWithAValidToken(t *testing.T) {
	app := csrfApp(t)
	for _, tc := range []struct{ name, host, origin string }{
		{"another host", "", "http://evil.example"},
		{"another port", "", "http://127.0.0.1:1"},
		// The instance's host is an IP address, which has no case.
		{"upper case, as Go compares exactly", "klog.example", "http://KLOG.EXAMPLE"},
		{"a longer host", "", "http://127.0.0.1.evil.example"},
		{"an opaque origin", "", "null"},
		{"APP_URL with another scheme on another Host", "klog.example", "https://127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantStatus(t, csrfLogin(t, app, map[string]string{"Host": tc.host, "Origin": tc.origin}), 419)
		})
	}
}

func TestCsrf_CSRF_PassesARequestWithNeitherHeaderToTheTokenCheck(t *testing.T) {
	app := csrfApp(t)
	wantRedirect(t, csrfLogin(t, app, nil), "/login")
	c := app.NewClient(t)
	c.Token("/login")
	wantStatus(t, send(t, app, c, call{method: "POST", path: "/login", form: failedLogin("wrong-token")}), 419)
}

func TestCsrf_CSRF_StillNeedsTheTokenWhenTheHeadersPass(t *testing.T) {
	app := csrfApp(t)
	c := app.NewClient(t)
	c.Token("/login")
	r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(""),
		header: map[string]string{"Sec-Fetch-Site": "same-origin"}})
	wantStatus(t, r, 419)
}

// The query string is read too (Laravel's input() merges it under the
// body; architecture 2.4 keeps that).
func TestCsrf_CSRF_AcceptsTheTokenFromTheXCSRFTOKENHeader(t *testing.T) {
	app := csrfApp(t)
	c := app.NewClient(t)
	token := c.Token("/login")
	r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(""),
		header: map[string]string{"X-CSRF-TOKEN": token}})
	wantRedirect(t, r, "/login")

	r = send(t, app, c, call{method: "POST", path: "/login?_token=" + url.QueryEscape(token), form: failedLogin("")})
	wantRedirect(t, r, "/login")
}

func TestCsrf_CSRF_RefusesATokenSentOnlyInXXSRFTOKEN(t *testing.T) {
	app := csrfApp(t)
	c := app.NewClient(t)
	token := c.Token("/login")
	r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(""),
		header: map[string]string{"X-XSRF-TOKEN": app.XSRFHeader(t, token)}})
	wantStatus(t, r, 419)
}

func TestCsrf_CSRF_SetsNoXSRFTOKENCookie(t *testing.T) {
	app := csrfApp(t)
	c := app.NewClient(t)
	page := c.Get("/login")
	wantStatus(t, page, 200)
	wantNoCookie(t, page, "XSRF-TOKEN")
	r := send(t, app, c, call{method: "POST", path: "/login", form: failedLogin(page.Token(t))})
	wantRedirect(t, r, "/login")
	wantNoCookie(t, r, "XSRF-TOKEN")
}

func TestCsrf_CSRF_LetsAGETWithCrossSiteHeadersThrough(t *testing.T) {
	app := csrfApp(t)
	r := send(t, app, app.NewClient(t), call{method: "GET", path: "/login",
		header: map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://evil.example"}})
	wantStatus(t, r, 200)
}

// An IPv6 Host keeps its brackets on both sides of the Origin check, as
// Go's url.Parse and the Host header write them.
func TestCsrf_OriginWithoutSecFetchSite_ComparesAnIPv6HostWithItsBrackets(t *testing.T) {
	app := csrfApp(t)
	host := instanceHost(t, app)
	port := host[strings.LastIndexByte(host, ':')+1:]
	for _, tc := range []struct {
		name, origin string
		want         int
	}{
		{"the same address and port", "http://[::1]:" + port, 302},
		{"another address", "http://[::2]:" + port, 419},
		{"another port", "http://[::1]:1", 419},
		{"no brackets", "http://::1:" + port, 419},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantStatus(t, csrfLogin(t, app, map[string]string{"Host": "[::1]:" + port, "Origin": tc.origin}), tc.want)
		})
	}
}
