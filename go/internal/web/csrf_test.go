package web_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/testkit"
)

// postLogin posts a login that fails validation, so a passed CSRF check
// redirects back (CsrfTest's postLogin; the PHP test's credentials are
// valid input that phase 4 handles). host is the Host header; token is
// the _token field, the session's when "valid".
func postLogin(t *testing.T, cl *testkit.Client, host string, header map[string]string, token string) *testkit.Response {
	t.Helper()
	form := url.Values{"email": {"nobody"}, "password": {"wrong"}}
	switch token {
	case "valid":
		form.Set("_token", cl.Token())
	case "":
	default:
		form.Set("_token", token)
	}
	r := cl.Request(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if host != "" {
		r.Host = host
	}
	for k, v := range header {
		if v == "valid" {
			v = cl.Token()
		}
		r.Header.Set(k, v)
	}
	return cl.Do(r)
}

func csrfClient(t *testing.T) *testkit.Client {
	t.Helper()
	cl := testkit.New(t).Client(t)
	cl.Token()
	return cl
}

func expectRedirect(t *testing.T, res *testkit.Response) {
	t.Helper()
	if res.Code != http.StatusFound {
		t.Errorf("status %d, want a redirect; body %.300s", res.Code, res.Body)
	}
}

func TestCsrf_CSRF_SecFetchSite_PassesSameOriginAndNone(t *testing.T) {
	for _, site := range []string{"same-origin", "none"} {
		t.Run("('"+site+"')", func(t *testing.T) {
			cl := csrfClient(t)
			expectRedirect(t, postLogin(t, cl, "", map[string]string{"Sec-Fetch-Site": site, "Origin": "http://evil.example"}, "valid"))
		})
	}
}

func TestCsrf_CSRF_SecFetchSite_RefusesAnyOtherValueEvenWithAValidToken(t *testing.T) {
	for _, site := range []string{"cross-site", "same-site", "SAME-ORIGIN", "unknown"} {
		t.Run("('"+site+"')", func(t *testing.T) {
			cl := csrfClient(t)
			postLogin(t, cl, "", map[string]string{"Sec-Fetch-Site": site}, "valid").Status(419)
		})
	}
}

func TestCsrf_CSRF_SecFetchSite_PassesACrossSiteRequestWhoseOriginIsExactlyAPPURL(t *testing.T) {
	cl := csrfClient(t)
	expectRedirect(t, postLogin(t, cl, "klog.example", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://localhost"}, "valid"))
}

func TestCsrf_CSRF_SecFetchSite_RefusesACrossSiteRequestWhoseOriginOnlyMatchesTheHost(t *testing.T) {
	cl := csrfClient(t)
	postLogin(t, cl, "klog.example", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://klog.example"}, "valid").Status(419)
}

func TestCsrf_CSRF_SecFetchSite_AnswersJSONWithTheCSRFMessage(t *testing.T) {
	cl := csrfClient(t)
	res := cl.PostJSON("/login", map[string]string{"_token": cl.Token()}, "Sec-Fetch-Site", "cross-site").Status(419)
	var body struct{ Message string }
	res.JSON(&body)
	if body.Message != "CSRF token mismatch." {
		t.Errorf("message %q", body.Message)
	}
}

func TestCsrf_CSRF_OriginWithoutSecFetchSite_PassesAnOriginWhoseHostIsTheHostHeader(t *testing.T) {
	for _, c := range []struct{ name, host, origin string }{
		{"Host and APP_URL", "", "http://localhost"},
		{"Host only", "klog.example", "http://klog.example"},
		{"Host with another scheme, as Go compares hosts only", "", "https://localhost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := csrfClient(t)
			expectRedirect(t, postLogin(t, cl, c.host, map[string]string{"Origin": c.origin}, "valid"))
		})
	}
}

func TestCsrf_CSRF_OriginWithoutSecFetchSite_PassesAnOriginThatIsExactlyAPPURLOnAnotherHost(t *testing.T) {
	cl := csrfClient(t)
	expectRedirect(t, postLogin(t, cl, "klog.example", map[string]string{"Origin": "http://localhost"}, "valid"))
}

func TestCsrf_CSRF_OriginWithoutSecFetchSite_RefusesAnyOtherOriginEvenWithAValidToken(t *testing.T) {
	for _, c := range []struct{ name, host, origin string }{
		{"another host", "", "http://evil.example"},
		{"another port", "", "http://localhost:8000"},
		{"upper case, as Go compares exactly", "", "http://LOCALHOST"},
		{"a longer host", "", "http://localhost.evil.example"},
		{"an opaque origin", "", "null"},
		{"APP_URL with another scheme on another Host", "klog.example", "https://localhost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := csrfClient(t)
			postLogin(t, cl, c.host, map[string]string{"Origin": c.origin}, "valid").Status(419)
		})
	}
}

func TestCsrf_CSRF_PassesARequestWithNeitherHeaderToTheTokenCheck(t *testing.T) {
	cl := csrfClient(t)
	expectRedirect(t, postLogin(t, cl, "", nil, "valid"))
	postLogin(t, cl, "", nil, "wrong-token").Status(419)
}

func TestCsrf_CSRF_StillNeedsTheTokenWhenTheHeadersPass(t *testing.T) {
	cl := csrfClient(t)
	postLogin(t, cl, "", map[string]string{"Sec-Fetch-Site": "same-origin"}, "").Status(419)
}

func TestCsrf_CSRF_AcceptsTheTokenFromTheXCSRFTOKENHeader(t *testing.T) {
	cl := csrfClient(t)
	expectRedirect(t, postLogin(t, cl, "", map[string]string{"X-CSRF-TOKEN": "valid"}, ""))
}

// PHP's test sends the encrypted XSRF-TOKEN cookie value Laravel used to
// accept; Go never decrypts the header, so the raw token stands in here.
// parity/csrf_test.go sends the encrypted form to both apps.
func TestCsrf_CSRF_RefusesATokenSentOnlyInXXSRFTOKEN(t *testing.T) {
	cl := csrfClient(t)
	postLogin(t, cl, "", map[string]string{"X-XSRF-TOKEN": "valid"}, "").Status(419)
}

func TestCsrf_CSRF_SetsNoXSRFTOKENCookie(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Get("/login").Status(200)
	expectRedirect(t, postLogin(t, cl, "", nil, "valid"))
	if _, ok := cl.Cookie("XSRF-TOKEN"); ok {
		t.Error("an XSRF-TOKEN cookie was set")
	}
}

func TestCsrf_CSRF_LetsAGETWithCrossSiteHeadersThrough(t *testing.T) {
	cl := testkit.New(t).Client(t)
	cl.Get("/login", "Sec-Fetch-Site", "cross-site", "Origin", "http://evil.example").Status(200)
}

func TestCsrf_TokenInTheQueryString(t *testing.T) {
	cl := csrfClient(t)
	r := cl.Request(http.MethodPost, "/login?_token="+url.QueryEscape(cl.Token()), strings.NewReader("email=nobody"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	expectRedirect(t, cl.Do(r))
}

func TestCsrf_TokenMustBeAString(t *testing.T) {
	cl := csrfClient(t)
	body, _ := json.Marshal(map[string]any{"_token": []string{cl.Token()}, "email": "x"})
	r := cl.Request(http.MethodPost, "/login", strings.NewReader(string(body)))
	r.Header.Set("Content-Type", "application/json")
	cl.Do(r).Status(419)
}

// An IPv6 Host and an IPv6 KLOG_URL keep their brackets in the Origin
// check: parse_url's host and Go's url.Parse both write [::1], so the
// trusted origin is http://[::1]:8000 as PHP builds APP_URL's.
func TestCsrf_IPv6HostsKeepTheirBrackets(t *testing.T) {
	ipv6URL := testkit.WithConfig(func(c *config.Config) {
		u, err := url.Parse("http://[::1]:8000")
		if err != nil {
			t.Fatal(err)
		}
		c.URL = u
	})
	for _, c := range []struct {
		name, host, site, origin string
		want                     int
	}{
		{"the Host header's own address", "[::1]:8000", "", "http://[::1]:8000", http.StatusFound},
		{"another address on the Host header", "[::1]:8000", "", "http://[::2]:8000", 419},
		{"KLOG_URL across sites", "klog.example", "cross-site", "http://[::1]:8000", http.StatusFound},
		{"KLOG_URL without its port", "klog.example", "cross-site", "http://[::1]", 419},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := testkit.New(t, ipv6URL).Client(t)
			cl.Token()
			header := map[string]string{"Origin": c.origin}
			if c.site != "" {
				header["Sec-Fetch-Site"] = c.site
			}
			postLogin(t, cl, c.host, header, "valid").Status(c.want)
		})
	}
}
