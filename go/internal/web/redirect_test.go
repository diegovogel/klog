package web_test

import (
	"net/http"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// backClient registers RedirectBackTest's POST /test/back, which answers
// back(), and a GET /previous that leaves "/previous" as the session's
// previous URL, standing in for withSession(['_previous' => ...]).
func backClient(t *testing.T) *testkit.Client {
	t.Helper()
	a := testkit.New(t)
	var srv *web.Server
	srv = server(t, a,
		web.Route{Method: "POST", Pattern: "/test/back", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
			return srv.Back(w, rq)
		}},
		web.Route{Method: "GET", Pattern: "/previous", Access: web.Public, Handle: func(w http.ResponseWriter, _ *web.Request) error {
			_, err := w.Write([]byte("previous"))
			return err
		}},
	)
	return testkit.NewClient(t, a, srv)
}

func TestRedirectBack_RedirectBack_GoesToASameOriginReferer(t *testing.T) {
	for _, c := range []struct{ name, referer, want string }{
		{"path and query", "http://localhost/settings?tab=account", "/settings?tab=account"},
		{"explicit default port", "http://localhost:80/settings", "/settings"},
		{"upper-case scheme and host", "HTTP://LOCALHOST/settings", "/settings"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := backClient(t)
			cl.Get("/previous").Status(200)
			cl.Post("/test/back", nil, "Referer", c.referer).RedirectsTo(c.want)
		})
	}
}

func TestRedirectBack_RedirectBack_GoesToTheSessionPreviousURLWhenTheRefererIsNotSameOrigin(t *testing.T) {
	for _, c := range []struct{ name, referer string }{
		{"another host", "http://evil.example/settings"},
		{"another scheme", "https://localhost/settings"},
		{"another port", "http://localhost:8080/settings"},
		{"a host that starts with the same name", "http://localhost.evil.example/settings"},
		{"protocol-relative", "//evil.example/settings"},
		{"a relative path", "/settings"},
		{"userinfo", "http://user@localhost/settings"},
		{"a backslash before the userinfo", `http://evil.example\@localhost/settings`},
		{"another scheme with the same host", "ftp://localhost/settings"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := backClient(t)
			cl.Get("/previous").Status(200)
			cl.Post("/test/back", nil, "Referer", c.referer).RedirectsTo("/previous")
		})
	}
}

func TestRedirectBack_RedirectBack_GoesToTheSessionPreviousURLWithoutAReferer(t *testing.T) {
	cl := backClient(t)
	cl.Get("/previous").Status(200)
	cl.Post("/test/back", nil).RedirectsTo("/previous")
}

func TestRedirectBack_RedirectBack_GoesToTheRootWithoutASameOriginRefererOrAPreviousURL(t *testing.T) {
	cl := backClient(t)
	cl.Post("/test/back", nil, "Referer", "http://evil.example/settings").RedirectsTo("/")
}

func TestRedirectBack_RedirectBack_SendsAFailedFormBackToASameOriginRefererOnly(t *testing.T) {
	cl := backClient(t)
	cl.Post("/login", nil, "Referer", "http://localhost/login").RedirectsTo("/login").SessionHasErrors("default", "email")
	cl.Post("/login", nil, "Referer", "http://evil.example/login").RedirectsTo("/").SessionHasErrors("default", "email")
}

func TestRedirectBack_PreviousURLStoredOnEligibleGETOnly(t *testing.T) {
	for _, c := range []struct {
		name   string
		method string
		header []string
		stored bool
	}{
		{"a GET", http.MethodGet, nil, true},
		{"a HEAD", http.MethodHead, nil, false},
		{"an ajax GET", http.MethodGet, []string{"X-Requested-With", "XMLHttpRequest"}, false},
		{"a prefetch (Purpose)", http.MethodGet, []string{"Purpose", "prefetch"}, false},
		{"a prefetch (Sec-Purpose)", http.MethodGet, []string{"Sec-Purpose", "Prefetch"}, false},
		{"a prefetch (X-Moz)", http.MethodGet, []string{"X-Moz", "prefetch"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := backClient(t)
			r := cl.Request(c.method, "/previous", nil)
			for i := 0; i+1 < len(c.header); i += 2 {
				r.Header.Set(c.header[i], c.header[i+1])
			}
			cl.Do(r)
			got := cl.Session().PreviousURL()
			if (got == "/previous") != c.stored {
				t.Errorf("previous URL %q, stored want %v", got, c.stored)
			}
		})
	}
	t.Run("query normalized and trailing slash trimmed", func(t *testing.T) {
		cl := backClient(t)
		cl.Get("/previous/?b=2&a=1&c[]=x%20y")
		if got := cl.Session().PreviousURL(); got != "/previous?a=1&b=2&c%5B0%5D=x%20y" {
			t.Errorf("previous URL %q", got)
		}
	})
	t.Run("not on a 404", func(t *testing.T) {
		cl := backClient(t)
		cl.Get("/previous")
		cl.Get("/no-such-page").Status(404)
		if got := cl.Session().PreviousURL(); got != "/previous" {
			t.Errorf("previous URL %q", got)
		}
	})
}

// parse_url keeps an IPv6 literal's brackets in the host, and so does
// Symfony's getHost, so a Referer naming the bracketed Host header is same
// origin (redirect_test.go in the parity suite).
func TestRedirectBack_IPv6HostKeepsItsBrackets(t *testing.T) {
	for _, c := range []struct{ name, host, referer, want string }{
		{"with a port", "[::1]:8000", "http://[::1]:8000/settings?tab=account", "/settings?tab=account"},
		{"without a port", "[::1]", "http://[::1]/settings", "/settings"},
		{"explicit default port", "[::1]", "http://[::1]:80/settings", "/settings"},
		{"upper-case hex digits", "[FE80::1]:8000", "http://[fe80::1]:8000/settings", "/settings"},
		{"another address", "[::1]:8000", "http://[::2]:8000/settings", "/previous"},
		{"another port", "[::1]:8000", "http://[::1]:8001/settings", "/previous"},
		{"the bare address", "[::1]:8000", "http://::1:8000/settings", "/previous"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := backClient(t)
			cl.Host = c.host
			cl.Get("/previous").Status(200)
			cl.Post("/test/back", nil, "Referer", c.referer).RedirectsTo(c.want)
		})
	}
}
