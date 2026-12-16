package web_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// TestClientIP_SymfonyRules: Symfony's getClientIps (normalizeAndFilterClientIps)
// and isSecure, with 10.0.0.0/8 trusted besides loopback (2.6).
func TestClientIP_SymfonyRules(t *testing.T) {
	a := testkit.New(t, testkit.WithEnv("KLOG_TRUSTED_PROXIES=127.0.0.1/32,::1/128,10.0.0.0/8"))
	srv := server(t, a)
	for _, c := range []struct {
		name, peer string
		xff        []string
		proto      string
		want       string
		https      bool
	}{
		{"an untrusted peer is the client", "203.0.113.5:1", []string{"198.51.100.7"}, "https", "203.0.113.5", false},
		{"a trusted peer without the header", "127.0.0.1:1", nil, "", "127.0.0.1", false},
		{"a trusted peer's appended entry", "127.0.0.1:1", []string{"198.51.100.7"}, "", "198.51.100.7", false},
		{"the rightmost untrusted entry wins over a spoofed one", "127.0.0.1:1", []string{"1.1.1.1, 198.51.100.7"}, "", "198.51.100.7", false},
		{"header lines are one list", "127.0.0.1:1", []string{"1.1.1.1", "198.51.100.7"}, "", "198.51.100.7", false},
		{"trusted entries are skipped", "127.0.0.1:1", []string{"198.51.100.7, 10.1.2.3"}, "", "198.51.100.7", false},
		{"an IPv4 port is stripped", "127.0.0.1:1", []string{"198.51.100.7:4444"}, "", "198.51.100.7", false},
		{"an IPv6 port and brackets are stripped", "127.0.0.1:1", []string{"[2001:db8::1]:4444"}, "", "2001:db8::1", false},
		{"bracketed IPv6 without a port", "127.0.0.1:1", []string{"[2001:db8::2]"}, "", "2001:db8::2", false},
		// The next five are Symfony's getClientIp for the same header (PHP 8.5):
		// an IPv4 port is stripped only when the element has exactly one colon,
		// and brackets are handled before that.
		{"IPv4 with two colons is not an address", "127.0.0.1:1", []string{"203.0.113.9, 198.51.100.7:1:2"}, "", "203.0.113.9", false},
		{"an IPv6 address with an embedded IPv4 one is kept", "127.0.0.1:1", []string{"203.0.113.9, 2001:db8::198.51.100.7"}, "", "2001:db8::c633:6407", false},
		{"a bracketed IPv4-mapped address with a port", "127.0.0.1:1", []string{"203.0.113.9, [::ffff:198.51.100.7]:4444"}, "", "::ffff:198.51.100.7", false},
		{"an IPv4 address with an empty port", "127.0.0.1:1", []string{"203.0.113.9, 198.51.100.7:"}, "", "198.51.100.7", false},
		{"an unclosed bracket drops the last character", "127.0.0.1:1", []string{"203.0.113.9, [2001:db8::4"}, "", "2001:db8::", false},
		{"invalid entries are dropped", "127.0.0.1:1", []string{"198.51.100.7, garbage, fe80::1%eth0"}, "", "198.51.100.7", false},
		{"all trusted: the leftmost trusted entry", "127.0.0.1:1", []string{"10.0.0.2, 10.0.0.3"}, "", "10.0.0.2", false},
		{"an IPv4-mapped peer is trusted", "[::ffff:127.0.0.1]:1", []string{"198.51.100.7"}, "", "198.51.100.7", false},
		{"an IPv6 loopback peer is trusted", "[::1]:1", []string{"198.51.100.7"}, "", "198.51.100.7", false},
		{"X-Forwarded-Proto https", "127.0.0.1:1", nil, "https", "127.0.0.1", true},
		{"X-Forwarded-Proto on", "127.0.0.1:1", nil, "on", "127.0.0.1", true},
		{"X-Forwarded-Proto ssl", "127.0.0.1:1", nil, "ssl", "127.0.0.1", true},
		{"X-Forwarded-Proto 1", "127.0.0.1:1", nil, "1", "127.0.0.1", true},
		{"X-Forwarded-Proto is case-insensitive", "127.0.0.1:1", nil, "HTTPS", "127.0.0.1", true},
		{"X-Forwarded-Proto first value only", "127.0.0.1:1", nil, "https, http", "127.0.0.1", true},
		{"X-Forwarded-Proto http", "127.0.0.1:1", nil, "http", "127.0.0.1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = c.peer
			for _, v := range c.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if c.proto != "" {
				r.Header.Set("X-Forwarded-Proto", c.proto)
			}
			ip, https := srv.ClientIP(r)
			if ip.String() != c.want || https != c.https {
				t.Errorf("got %s, https %v; want %s, https %v", ip, https, c.want, c.https)
			}
		})
	}
}

// TestClientIP_HTTPSFromATrustedProxy: behind nginx, X-Forwarded-Proto
// https from the trusted peer makes the session cookie Secure and lets
// back() accept an https Referer of the same host; from any other peer it
// changes nothing.
func TestClientIP_HTTPSFromATrustedProxy(t *testing.T) {
	for _, c := range []struct {
		name, peer string
		secure     bool
	}{
		{"trusted peer", "127.0.0.1:1234", true},
		{"untrusted peer", "203.0.113.5:1234", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t)
			var srv *web.Server
			srv = server(t, a, web.Route{Method: "POST", Pattern: "/test/back", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
				return srv.Back(w, rq)
			}})
			cl := testkit.NewClient(t, a, srv)
			cl.RemoteAddr = c.peer
			cl.Header.Set("X-Forwarded-Proto", "https")
			res := cl.Get("/login").Status(200)
			cookie := res.Header.Get("Set-Cookie")
			if cookie == "" || strings.Contains(cookie, "; Secure") != c.secure {
				t.Errorf("Set-Cookie %q, want Secure %v", cookie, c.secure)
			}
			want := "/login" // the session's previous URL
			if c.secure {
				want = "/settings"
			}
			cl.Post("/test/back", nil, "Referer", "https://localhost/settings").RedirectsTo(want)
		})
	}
}
