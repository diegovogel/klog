package netguard

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const page = "http://pub.invalid/page"

func TestPublicHttpClient_ConnectsToTheAddressItChecked(t *testing.T) {
	w := newWire(t, pages(nil))
	res, err := get(w.client(), page)
	if err != nil || string(res.Body) != "path /page" {
		t.Fatalf("Do = %+v, %v", res, err)
	}
	if !slices.Equal(w.dials(), []string{public1 + ":80"}) {
		t.Errorf("dialed %v", w.dials())
	}
	if !slices.Equal(w.resolver.asked, []string{"pub.invalid"}) {
		t.Errorf("looked up %v", w.resolver.asked)
	}
}

func TestPublicHttpClient_FollowsARedirectToAPublicHost(t *testing.T) {
	w := newWire(t, pages(map[string]string{
		"/to-public": answer("302 Found", "", "Location: http://other.invalid/page"),
	}))
	res, err := get(w.client(), "http://pub.invalid/to-public")
	if err != nil || string(res.Body) != "path /page" {
		t.Fatalf("Do = %+v, %v", res, err)
	}
	if !slices.Equal(w.dials(), []string{public1 + ":80", public2 + ":80"}) {
		t.Errorf("dialed %v: each hop goes to its own checked address", w.dials())
	}
}

func TestPublicHttpClient_StopsAtARedirectToANonPublicHostEvenWhenTheCallerTurnsRedirectsOn(t *testing.T) {
	// Go has no option to turn redirects on or off.
	w := newWire(t, pages(map[string]string{
		"/to-inside": answer("302 Found", "", "Location: http://127.0.0.1:8080/secret"),
	}))
	_, err := get(w.client(), "http://pub.invalid/to-inside")
	if !errors.Is(err, ErrNotPublic) || err.Error() != "127.0.0.1 is not a public host" {
		t.Fatalf("Do = %v", err)
	}
	if !slices.Equal(w.requests(), []string{"GET /to-inside @pub.invalid"}) || len(w.dials()) != 1 {
		t.Errorf("requests %v, dialed %v: nothing may go inside", w.requests(), w.dials())
	}
}

func TestPublicHttpClient_TriesEveryAddressTheHostResolvesToNotOnlyTheLast(t *testing.T) {
	for _, tc := range []struct {
		name  string
		addrs []string
	}{
		{"the reachable one first", []string{public1, public2}},
		{"the reachable one last", []string{public2, public1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWire(t, pages(nil))
			w.resolver.hosts["pub.invalid"] = tc.addrs
			w.down[public2+":80"] = true
			res, err := get(w.client(), page)
			if err != nil || string(res.Body) != "path /page" {
				t.Fatalf("Do = %+v, %v", res, err)
			}
			if got := w.dials(); got[len(got)-1] != public1+":80" {
				t.Errorf("dialed %v", got)
			}
		})
	}
}

// Go has no option a caller sets a proxy with: the environment's is the one
// there is to ignore.
func TestPublicHttpClient_IgnoresAProxySetByTheCaller(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("http_proxy", "http://127.0.0.1:9")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:9")
	w := newWire(t, pages(nil))
	res, err := get(w.client(), page)
	if err != nil || string(res.Body) != "path /page" {
		t.Fatalf("Do = %+v, %v", res, err)
	}
	if !slices.Equal(w.dials(), []string{public1 + ":80"}) {
		t.Errorf("dialed %v", w.dials())
	}
	// The environment is read once per process, so the request alone proves
	// little here.
	if w.client().transport(context.Background(), "pub.invalid", nil, 80, time.Time{}).Proxy != nil {
		t.Error("the transport takes a proxy")
	}
}

func TestPublicHttpClient_RefusesAHostCURLCannotPin(t *testing.T) {
	for _, host := range []string{"-a.localhost", "+a.localhost"} {
		t.Run("('"+host+"')", func(t *testing.T) {
			w := newWire(t, pages(nil))
			w.resolver.hosts[host] = []string{public1}
			_, err := get(w.client(), "http://"+host+"/secret")
			if !errors.Is(err, ErrNotPublic) || !strings.Contains(err.Error(), "cannot be pinned") {
				t.Fatalf("Do = %v", err)
			}
			if len(w.dials()) != 0 || w.resolver.lookups() != 0 {
				t.Errorf("dialed %v, looked up %v", w.dials(), w.resolver.asked)
			}
		})
	}
}

// sized answers /bytes/N with N bytes and /gzip/N with them compressed.
func sized(head []string) string {
	target := strings.Split(head[0], " ")[1]
	if target == "/large-redirect" {
		return answer("302 Found", strings.Repeat("a", 2000), "Location: http://pub.invalid/bytes/1")
	}
	kind, size, _ := strings.Cut(strings.TrimPrefix(target, "/"), "/")
	n, _ := strconv.Atoi(size)
	body := strings.Repeat("a", n)
	if kind == "gzip" {
		return answer("200 OK", gzipped(body), "Content-Encoding: gzip")
	}
	return answer("200 OK", body)
}

func getSized(c *Client, path string, limit int64) (*Response, error) {
	return c.Do(context.Background(), Request{Method: "GET", URL: "http://pub.invalid" + path, MaxBody: limit, Timeout: 5 * time.Second})
}

func TestPublicHttpClient_ABodySizeLimit_ReadsABodyOfExactlyTheLimit(t *testing.T) {
	c := newWire(t, sized).client()
	for _, path := range []string{"/bytes/1000", "/gzip/1000"} {
		if res, err := getSized(c, path, 1000); err != nil || len(res.Body) != 1000 {
			t.Errorf("%s: %v", path, err)
		}
	}
	// The default is MaxBodyBytes.
	if res, err := getSized(c, "/bytes/5242880", 0); err != nil || len(res.Body) != MaxBodyBytes {
		t.Errorf("5 MiB: %v", err)
	}
}

func TestPublicHttpClient_ABodySizeLimit_RefusesALongerBodyCountedAfterDecompression(t *testing.T) {
	// Compressed here, not while the request's timeout runs.
	bomb := answer("200 OK", gzipped(strings.Repeat("a", 100<<20)), "Content-Encoding: gzip")
	c := newWire(t, func(head []string) string {
		if strings.HasPrefix(head[0], "GET /bomb ") {
			return bomb
		}
		return sized(head)
	}).client()
	for _, tc := range []struct {
		name, path string
		limit      int64
	}{
		{"one byte over", "/bytes/1001", 1000},
		{"small on the wire", "/gzip/100000", 1000},
		{"the body of a redirect", "/large-redirect", 1000},
		{"one byte over 5 MiB", "/bytes/5242881", 0},
		{"a gzip bomb", "/bomb", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := getSized(c, tc.path, tc.limit); !errors.Is(err, ErrTooLarge) {
				t.Errorf("Do = %v, want ErrTooLarge", err)
			}
		})
	}
}

func TestPublicHttpClient_ABodySizeLimit_CountsEachRequestOnItsOwn(t *testing.T) {
	c := newWire(t, sized).client()
	for range 2 {
		if res, err := getSized(c, "/bytes/900", 1000); err != nil || len(res.Body) != 900 {
			t.Errorf("Do = %v", err)
		}
	}
}

// PHP's HostValidator::shouldPinDns says which hosts are pinned. Go connects
// to checked addresses only, so what is left of the question is which hosts
// are looked up.
func TestUrlCheckController_HostValidatorShouldPinDns_ReturnsTrueForHostnamesThatNeedDNSPinning(t *testing.T) {
	w := newWire(t, pages(map[string]string{"/a": answer("302 Found", "", "Location: /b")}))
	if _, err := get(w.client(), "http://pub.invalid/a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.resolver.asked, []string{"pub.invalid", "pub.invalid"}) {
		t.Errorf("looked up %v, want once for each hop", w.resolver.asked)
	}
	if !slices.Equal(w.dials(), []string{public1 + ":80", public1 + ":80"}) {
		t.Errorf("dialed %v", w.dials())
	}
}

func checkLiteral(t *testing.T, url, dialed string) {
	t.Helper()
	w := newWire(t, pages(nil))
	if _, err := get(w.client(), url); err != nil {
		t.Fatal(err)
	}
	if w.resolver.lookups() != 0 || !slices.Equal(w.dials(), []string{dialed}) {
		t.Errorf("looked up %v, dialed %v", w.resolver.asked, w.dials())
	}
}

func TestUrlCheckController_HostValidatorShouldPinDns_ReturnsFalseForIPv4LiteralHosts(t *testing.T) {
	checkLiteral(t, "http://93.184.215.14/", "93.184.215.14:80")
}

func TestUrlCheckController_HostValidatorShouldPinDns_ReturnsFalseForBracketedIPv6LiteralHostsNoDNSLookupHappensCURLRejectsBracketedResolveEntries(t *testing.T) {
	checkLiteral(t, "http://[2606:4700:4700::1111]:8080/", "[2606:4700:4700::1111]:8080")
}

func TestUrlCheckController_HostValidatorShouldPinDns_ReturnsFalseForBareIPv6LiteralHosts(t *testing.T) {
	res := &fakeResolver{}
	addrs, err := ResolvePublic(context.Background(), res, "2606:4700:4700::1111")
	if err != nil || len(addrs) != 1 || res.lookups() != 0 {
		t.Errorf("ResolvePublic = %v, %v, looked up %v", addrs, err, res.asked)
	}
}

func TestUrlCheckController_HostValidatorCurlResolveEntry_ListsEveryAddressInOneEntrySoCURLTriesEachInsteadOfOnlyTheLast(t *testing.T) {
	w := newWire(t, pages(nil))
	w.resolver.hosts["pub.invalid"] = []string{public1, public2, "93.184.215.16"}
	w.down[public1+":80"] = true
	w.down[public2+":80"] = true
	if _, err := get(w.client(), page); err != nil {
		t.Fatal(err)
	}
	want := []string{public1 + ":80", public2 + ":80", "93.184.215.16:80"}
	if !slices.Equal(w.dials(), want) {
		t.Errorf("dialed %v, want %v", w.dials(), want)
	}
}

func TestUrlCheckController_HostValidatorCurlResolveEntry_BracketsIPv6Addresses(t *testing.T) {
	w := newWire(t, pages(nil))
	w.resolver.hosts["pub.invalid"] = []string{"2606:4700:4700::1111", public1}
	w.down["[2606:4700:4700::1111]:80"] = true
	if _, err := get(w.client(), page); err != nil {
		t.Fatal(err)
	}
	want := []string{"[2606:4700:4700::1111]:80", public1 + ":80"}
	if !slices.Equal(w.dials(), want) {
		t.Errorf("dialed %v, want %v", w.dials(), want)
	}
}

// The request heads PHP's client sends.
func TestClient_RequestHeads(t *testing.T) {
	w := newWire(t, pages(map[string]string{
		"/cookie":       answer("302 Found", "", "Location: /ok", "Set-Cookie: a=1; Path=/", "Set-Cookie: s=2; Secure"),
		"/cookie-away":  answer("302 Found", "", "Location: http://other.invalid/ok", "Set-Cookie: a=1"),
		"/login":        answer("302 Found", "", "Location: http://u:p@pub.invalid/ok"),
		"/away":         answer("302 Found", "", "Location: http://other.invalid/ok"),
		"/news/article": answer("302 Found", "", "Location: /session/check", "Set-Cookie: sid=1"),
	}))
	c := w.client()
	do := func(r Request) []string {
		t.Helper()
		w.mu.Lock()
		w.heads = nil
		w.mu.Unlock()
		r.UserAgent, r.Timeout = "Klog/1.0 (test)", 5*time.Second
		if _, err := c.Do(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		var out []string
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, h := range w.heads {
			out = append(out, strings.Join(h, "|"))
		}
		return out
	}
	const agent = "|User-Agent: Klog/1.0 (test)"
	for _, tc := range []struct {
		name string
		r    Request
		want []string
	}{
		{"a bare GET", Request{Method: "GET", URL: "http://pub.invalid"}, []string{"GET / HTTP/1.1|Host: pub.invalid" + agent}},
		{"a range and a port", Request{Method: "GET", URL: "http://PUB.invalid:8080/x?q=1#f", Range: "bytes=0-0"},
			[]string{"GET /x?q=1 HTTP/1.1|Host: pub.invalid:8080" + agent + "|Range: bytes=0-0"}},
		{"userinfo", Request{Method: "HEAD", URL: "http://user:p%40ss@pub.invalid/"},
			[]string{"HEAD / HTTP/1.1|Host: pub.invalid" + agent + "|Authorization: Basic dXNlcjpwQHNz"}},
		{"a user alone", Request{Method: "GET", URL: "http://user@pub.invalid/"},
			[]string{"GET / HTTP/1.1|Host: pub.invalid" + agent + "|Authorization: Basic dXNlcjo="}},
		{"cookies go back to their host", Request{Method: "GET", URL: "http://pub.invalid/cookie"},
			[]string{"GET /cookie HTTP/1.1|Host: pub.invalid" + agent, "GET /ok HTTP/1.1|Host: pub.invalid" + agent + "|Cookie: a=1"}},
		{"and to another directory", Request{Method: "GET", URL: "http://pub.invalid/news/article"},
			[]string{"GET /news/article HTTP/1.1|Host: pub.invalid" + agent, "GET /session/check HTTP/1.1|Host: pub.invalid" + agent + "|Cookie: sid=1"}},
		{"and to no other", Request{Method: "GET", URL: "http://pub.invalid/cookie-away"},
			[]string{"GET /cookie-away HTTP/1.1|Host: pub.invalid" + agent, "GET /ok HTTP/1.1|Host: other.invalid" + agent}},
		{"userinfo of a redirect", Request{Method: "GET", URL: "http://pub.invalid/login"},
			[]string{"GET /login HTTP/1.1|Host: pub.invalid" + agent, "GET /ok HTTP/1.1|Host: pub.invalid" + agent + "|Authorization: Basic dTpw"}},
		{"userinfo stays behind", Request{Method: "GET", URL: "http://u:p@pub.invalid/away"},
			[]string{"GET /away HTTP/1.1|Host: pub.invalid" + agent + "|Authorization: Basic dTpw", "GET /ok HTTP/1.1|Host: other.invalid" + agent}},
		{"a path as libcurl writes it", Request{Method: "GET", URL: "http://pub.invalid/a/%2e%2E/b/./c%c3%a9 d?e=%2e/../f"},
			[]string{"GET /b/c%C3%A9%20d?e=%2e/../f HTTP/1.1|Host: pub.invalid" + agent}},
		{"leading slashes", Request{Method: "GET", URL: "//http://pub.invalid//a//"}, []string{"GET //a// HTTP/1.1|Host: pub.invalid" + agent}},
		{"template expressions", Request{Method: "GET", URL: "http://pub.invalid/{x}/{a{b}c}/{}{+y}"},
			[]string{"GET //c%7D/%7B%7D HTTP/1.1|Host: pub.invalid" + agent}},
	} {
		if got := do(tc.r); !slices.Equal(got, tc.want) {
			t.Errorf("%s: sent %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Each case is what PHP's client did with the same Location.
func TestClient_Redirects(t *testing.T) {
	to := func(status, location string) string { return answer(status+" Moved", "", "Location: "+location) }
	routes := map[string]string{
		"/empty": to("302", ""), "/fragment": to("302", "#f"), "/query": to("302", "?q=1"), "/query?q=1": to("302", "?q=1"),
		"/two":  answer("302 Found", "", "Location: /ok", "Location: /other"),
		"/two2": answer("200 OK", "", "Location: /ok", "Location: /other"),
		"/same": answer("302 Found", "", "Location: /ok", "Location: /ok"),
		"/ftp":  to("302", "ftp://pub.invalid/x"), "/file": to("302", "file:///etc/passwd"),
		"/mailto": to("302", "mailto:a@b.invalid"), "/colon": to("302", "a:b"), "/nohost": to("302", "http:/x"),
		"/bare": to("302", "http://"), "/slashes": to("302", "////x"), "/port": to("302", ":80"),
		"/private": to("302", "http://priv.invalid/"), "/literal": to("302", "http://[::1]/"),
		// curl skips an empty Location; the rest are joined.
		"/empty-after":  answer("302 Found", "", "Location: /ok", "Location:"),
		"/empty-before": answer("302 Found", "", "Location:", "Location: /ok"),
		"/noloc":        answer("302 Found", "ab"),
		// A redirect whose coded body stops short is followed all the same.
		"/cut-coded": answer("302 Found", gzipped("ab")[:8], "Content-Encoding: gzip", "Location: /ok"),
		"/created":   answer("201 Created", "", "Location: /ok"),
		"/cut":       "HTTP/1.1 302 Found\r\nLocation: /ok\r\nContent-Length: 100\r\n\r\nx",
		"/net":       to("302", "//other.invalid/ok"),
	}
	for _, status := range []string{"300", "301", "303", "304", "305", "307", "308", "399"} {
		routes["/s"+status] = to(status, "/ok")
	}
	for i := range 6 {
		routes["/r"+strconv.Itoa(i)] = to("302", "/r"+strconv.Itoa(i+1))
	}
	w := newWire(t, pages(routes))
	c := w.client()

	for path, want := range map[string]string{
		"/s300": "path /ok", "/s301": "path /ok", "/s303": "path /ok", "/s304": "path /ok", "/s305": "path /ok",
		"/s307": "path /ok", "/s308": "path /ok", "/s399": "path /ok", "/same": "path /ok,%20/ok",
		"/noloc": "ab", "/created": "", "/cut-coded": "path /ok", "/empty-after": "path /ok,%20", "/empty-before": "path /,%20/ok", "/net": "path /ok", "/r2": "path /r6", "/r1": "path /r6",
	} {
		res, err := get(c, "http://pub.invalid"+path)
		if err != nil || string(res.Body) != want {
			t.Errorf("%s = %+v, %v; want %q", path, res, err, want)
		}
	}
	for path, want := range map[string]error{
		"/r0": ErrTooManyRedirects, "/empty": ErrTooManyRedirects, "/fragment": ErrTooManyRedirects,
		"/query": ErrTooManyRedirects, "/two": ErrBadURL, "/two2": ErrBadURL,
		"/ftp": ErrRedirectScheme, "/file": ErrRedirectScheme, "/mailto": ErrRedirectScheme, "/colon": ErrRedirectScheme,
		"/nohost": ErrNotPublic, "/private": ErrNotPublic, "/literal": ErrNotPublic,
		"/bare": ErrBadURL, "/slashes": ErrBadURL, "/port": ErrBadURL, "/cut": io.ErrUnexpectedEOF,
	} {
		if res, err := get(c, "http://pub.invalid"+path); !errors.Is(err, want) {
			t.Errorf("%s = %+v, %v; want %v", path, res, err, want)
		}
	}
}

// Each case is what PHP's client did with the same bytes, but for those
// marked stricter: net/http refuses a head libcurl reads.
func TestClient_Responses(t *testing.T) {
	ok := func(fields ...string) string { return answer("200 OK", "ab", fields...) }
	coded := func(coding, body string) string { return answer("200 OK", body, "Content-Encoding: "+coding) }
	chunked := "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n"
	gz, zl, fl := gzipped("ab"), zlibbed("ab"), deflated("ab")

	good := map[string]struct{ out, body string }{
		"interim 100":       {"HTTP/1.1 100 Continue\r\n\r\n" + ok(), "ab"},
		"interim 103":       {"HTTP/1.1 103 Early Hints\r\nLink: x\r\n\r\n" + ok(), "ab"},
		"204":               {"HTTP/1.1 204 No Content\r\n\r\n", ""},
		"404":               {answer("404 Not Found", "ab"), "ab"},
		"599":               {answer("599 X", "ab"), "ab"},
		"chunked":           {chunked + "\r\n2\r\nab\r\n0\r\n\r\n", "ab"},
		"length and chunks": {chunked + "Content-Length: 1\r\n\r\n2\r\nab\r\n0\r\n\r\n", "ab"},
		"no length":         {"HTTP/1.1 200 OK\r\n\r\nab", "ab"},
		"the same length":   {ok("Content-Length: 2"), "ab"},
		"folded":            {ok("X-A: a\r\n b"), "ab"},
		"space before :":    {ok("X-Y : x"), "ab"},
		"HTTP/1.0":          {"HTTP/1.0 200 OK\r\n\r\nab", "ab"},
		"HTTP/2.0":          {"HTTP/2.0 200 OK\r\nContent-Length: 2\r\n\r\nab", "ab"},
		"bare line feeds":   {"HTTP/1.1 200\nContent-Length: 2\n\nab", "ab"},
		"a 99 KiB header":   {ok("X-Big: " + strings.Repeat("a", 99<<10)), "ab"},
		"gzip":              {coded("gzip", gz), "ab"},
		"x-gzip":            {coded("x-gzip", gz), "ab"},
		"upper case":        {coded("GZip", gz), "ab"},
		"zlib":              {coded("deflate", zl), "ab"},
		"raw deflate":       {coded("deflate", fl), "ab"},
		"after raw deflate": {coded("deflate", fl+"junk"), "ab"},
		"twice":             {coded("gzip,gzip", gzipped(gz)), "ab"},
		"two codings":       {coded("gzip, deflate", zlibbed(gz)), "ab"},
		"two fields":        {answer("200 OK", zlibbed(gz), "Content-Encoding: gzip", "Content-Encoding: deflate"), "ab"},
		"five codings":      {coded("identity,identity,identity,identity,gzip", gz), "ab"},
		"identity":          {coded("identity", "ab"), "ab"},
		"none":              {coded("none", "ab"), "ab"},
		"no coding":         {coded("", "ab"), "ab"},
		"empty gzip":        {coded("gzip", ""), ""},
		"empty br":          {coded("br", ""), ""},
		"zlib called gzip":  {coded("gzip", zl), "ab"},
		// A stream that stops inside a whole body keeps what it held, as
		// libcurl up to 8.23 does (production has 8.5).
		"cut gzip":            {coded("gzip", gz[:len(gz)-4]), "ab"},
		"gzip with no end":    {coded("gzip", gz[:len(gz)-8]), "ab"},
		"cut gzip header":     {coded("gzip", gz[:6]), ""},
		"one byte of gzip":    {coded("gzip", gz[:1]), ""},
		"cut zlib":            {coded("deflate", zl[:len(zl)-5]), "ab"},
		"cut zlib as gzip":    {coded("gzip", zl[:len(zl)-4]), "ab"},
		"one byte of deflate": {coded("deflate", "x"), ""},
		"cut outer of two":    {coded("gzip, gzip", gzipped(gz)[:len(gzipped(gz))-8]), "ab"},
		"cut inner of two":    {coded("gzip, gzip", gzipped(gz[:len(gz)-8])), "ab"},
		"100 headers":         {ok(slices.Repeat([]string{"a:"}, 100)...), "ab"},
	}
	bad := map[string]string{
		"only interim":                 "HTTP/1.1 100 Continue\r\n\r\n",
		"101":                          "HTTP/1.1 101 Switching Protocols\r\n\r\n",
		"600":                          answer("600 X", ""),
		"999":                          answer("999 X", ""),
		"099":                          answer("099 X", ""),
		"nothing":                      "",
		"ICY":                          "ICY 200 OK\r\n\r\nab",
		"no status line":               "garbage\r\n\r\nab",
		"HTTP/1.2":                     "HTTP/1.2 200 OK\r\nContent-Length: 2\r\n\r\nab",
		"short body":                   "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nx",
		"short body, nothing":          "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n",
		"short 404":                    "HTTP/1.1 404 X\r\nContent-Length: 100\r\n\r\nx",
		"cut chunk":                    chunked + "\r\n5\r\nhel",
		"no last chunk":                chunked + "\r\n2\r\nab\r\n0\r\n",
		"two lengths":                  ok("Content-Length: 3"),
		"a length that is a list":      "HTTP/1.1 200 OK\r\nContent-Length: 2, 2\r\n\r\nab", // stricter
		"a length of letters":          "HTTP/1.1 200 OK\r\nContent-Length: ab\r\n\r\nab",
		"a negative length":            "HTTP/1.1 200 OK\r\nContent-Length: -1\r\n\r\nab",
		"transfer coding":              "HTTP/1.1 200 OK\r\nTransfer-Encoding: gzip\r\n\r\n" + gz,
		"transfer identity":            "HTTP/1.1 200 OK\r\nTransfer-Encoding: identity\r\n\r\nab", // stricter
		"a field with no colon":        ok("NoColon"),
		"a space in a name":            ok("Bad Name: x"),
		"a control character":          ok("X-A: a\x01b"),
		"a NUL":                        ok("X-A: a\x00b"),
		"a 110 KiB header":             ok("X-Big: " + strings.Repeat("a", 110<<10)),
		"320 KiB of headers":           ok(slices.Repeat([]string{"X-M: " + strings.Repeat("a", 1000)}, 320)...),
		"six codings":                  coded("identity,identity,identity,identity,identity,identity", "ab"),
		"bad gzip":                     coded("gzip", "not gzip at all"),
		"short body of gzip":           "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 500\r\n\r\n" + gz[:len(gz)-8],
		"short chunk of gzip":          chunked + "Content-Encoding: gzip\r\n\r\n" + strconv.FormatInt(int64(len(gz)), 16) + "\r\n" + gz[:len(gz)-8],
		"short body after raw deflate": "HTTP/1.1 200 OK\r\nContent-Encoding: deflate\r\nContent-Length: 100\r\n\r\n" + fl,
		"data after the outer of two, the inner cut": coded("gzip, gzip", gzipped("\x1f")+"junk"),
		"not gzip and short":                         coded("gzip", "junk!"),
		"HTTP/0.9":                                   "HTTP/0.9 200 OK\r\nContent-Length: 2\r\n\r\nab",
		"a NUL in the status line":                   "HTTP/1.1 200 O\x00K\r\nContent-Length: 2\r\n\r\nab",
		"a return in the status line":                "HTTP/1.1 200 O\rK\r\nContent-Length: 2\r\n\r\nab",
		"a 110 KiB status line":                      answer("200 "+strings.Repeat("a", 110<<10), "ab"),
		"5100 headers":                               ok(slices.Repeat([]string{"a:"}, 5100)...),
		"bad checksum":                               coded("gzip", gz[:len(gz)-8]+"XXXXXXXX"),
		"after gzip":                                 coded("gzip", gz+"junk"),
		"two gzip members":                           coded("gzip", gz+gz),
		"after zlib":                                 coded("deflate", zl+"junk"),
		"bad zlib checksum":                          coded("deflate", zl[:len(zl)-4]+"XXXX"),
		"compress":                                   coded("compress", "abc"),
		"unknown":                                    coded("foo", "abc"),
		"br":                                         coded("br", "abc"),   // PHP decodes it
		"zstd":                                       coded("zstd", "abc"), // PHP decodes it
		"bad gzip on a 404":                          answer("404 X", "junk!", "Content-Encoding: gzip"),
	}

	var answers []string
	w := newWire(t, func(head []string) string {
		n, _ := strconv.Atoi(strings.TrimPrefix(strings.Split(head[0], " ")[1], "/"))
		return answers[n]
	})
	c := w.client()
	for name, tc := range good {
		answers = append(answers, tc.out)
		res, err := get(c, "http://pub.invalid/"+strconv.Itoa(len(answers)-1))
		if err != nil || string(res.Body) != tc.body {
			t.Errorf("%s: %+v, %v; want %q", name, res, err, tc.body)
		}
	}
	for name, out := range bad {
		answers = append(answers, out)
		if res, err := get(c, "http://pub.invalid/"+strconv.Itoa(len(answers)-1)); err == nil {
			t.Errorf("%s: %+v, want an error", name, res)
		}
	}
}

func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func zlibbed(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func deflated(s string) string {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.DefaultCompression)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.String()
}

func TestProbe(t *testing.T) {
	head405 := func(get string) func([]string) string {
		return func(head []string) string {
			switch target := strings.Split(head[0], " ")[1]; {
			case strings.HasPrefix(head[0], "HEAD "):
				return answer("405 Method Not Allowed", "", "Set-Cookie: seen=1")
			case target == "/page":
				return get
			}
			return answer("302 Found", strings.Repeat("a", 100), "Location: /page")
		}
	}
	for _, tc := range []struct {
		name, get, url string
		status         int
		err            error
	}{
		// The body is never read: a server that holds it back delays nothing.
		{"the final body", "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nx" + hold, page, 200, nil},
		{"a body over the limit", answer("206 Partial Content", strings.Repeat("a", MaxBodyBytes+1)), page, 206, nil},
		{"after a redirect", answer("416 X", ""), "http://pub.invalid/to", 416, nil},
		{"a body that is not what it says", "HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 3\r\n\r\nbad", page, 200, nil},
		{"a redirect body over the limit",
			answer("302 Found", strings.Repeat("a", MaxBodyBytes+1), "Location: /to"), page, 0, ErrTooLarge},
		{"a cut redirect body", "HTTP/1.1 302 X\r\nLocation: /x\r\nContent-Length: 100\r\n\r\nx", page, 0, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWire(t, head405(tc.get))
			start := time.Now()
			status, err := w.client().Probe(context.Background(), tc.url)
			if status != tc.status || !errors.Is(err, tc.err) {
				t.Errorf("Probe = %d, %v; want %d, %v", status, err, tc.status, tc.err)
			}
			if time.Since(start) > 3*time.Second {
				t.Errorf("took %s", time.Since(start))
			}
		})
	}

	w := newWire(t, func(head []string) string {
		if strings.HasPrefix(head[0], "HEAD ") {
			return answer("501 Not Implemented", "", "Set-Cookie: seen=1")
		}
		return answer("200 OK", "")
	})
	if status, err := w.client().Probe(context.Background(), page); status != 200 || err != nil {
		t.Fatalf("Probe = %d, %v", status, err)
	}
	var got []string
	for _, h := range w.heads {
		got = append(got, strings.Join(h, "|"))
	}
	// Nothing of the HEAD is carried to the GET, its cookie included.
	want := []string{
		"HEAD /page HTTP/1.1|Host: pub.invalid|User-Agent: Klog/1.0 (URL check)",
		"GET /page HTTP/1.1|Host: pub.invalid|User-Agent: Klog/1.0 (URL check)|Range: bytes=0-0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("sent %q", got)
	}
}

func TestClient_Timeouts(t *testing.T) {
	w := newWire(t, func(head []string) string {
		if strings.Contains(head[0], "/slow ") {
			return hold
		}
		if strings.Contains(head[0], "/stalls ") {
			return "HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nx" + hold
		}
		time.Sleep(60 * time.Millisecond)
		n, _ := strconv.Atoi(strings.TrimPrefix(strings.Split(head[0], " ")[1], "/hop"))
		if n < 4 {
			return answer("302 Found", "", "Location: /hop"+strconv.Itoa(n+1))
		}
		return answer("200 OK", "done")
	})
	c := w.client()
	for _, path := range []string{"/slow", "/stalls"} {
		start := time.Now()
		_, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://pub.invalid" + path, Timeout: 100 * time.Millisecond})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want a timeout", path, err)
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s took %s", path, took)
		}
	}
	// The limit is for each hop: five of 60 ms pass under 200 ms.
	res, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://pub.invalid/hop0", Timeout: 200 * time.Millisecond})
	if err != nil || string(res.Body) != "done" {
		t.Errorf("Do = %+v, %v", res, err)
	}

	// A connection that is never accepted ends at the connect timeout.
	var dialing sync.WaitGroup
	stuck := NewClient(Config{Resolver: w.resolver, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		dialing.Add(1)
		defer dialing.Done()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, errors.New("the dial was never canceled")
		}
	}})
	for _, url := range []string{page, "https://pub.invalid/"} {
		start := time.Now()
		_, err := stuck.Do(context.Background(), Request{Method: "GET", URL: url, ConnectTimeout: 100 * time.Millisecond})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
			t.Errorf("%s: %v after %s", url, err, time.Since(start))
		}
		// And a canceled request leaves no dial behind.
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		start = time.Now()
		if _, err := stuck.Do(ctx, Request{Method: "GET", URL: url}); err == nil || time.Since(start) > 2*time.Second {
			t.Errorf("%s: %v after %s", url, err, time.Since(start))
		}
		cancel()
		dialing.Wait()
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s: the dial outlived its request by %s", url, took)
		}
	}
}

// slowResolver answers only when its caller gives up.
type slowResolver struct{}

func (slowResolver) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestClient_SlowLookupIsAFailedOne(t *testing.T) {
	c := NewClient(Config{Resolver: slowResolver{}})
	_, err := c.Do(context.Background(), Request{Method: "GET", URL: page, Timeout: 20 * time.Millisecond})
	if !errors.Is(err, ErrNotPublic) {
		t.Errorf("Do = %v, want ErrNotPublic", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := c.Do(ctx, Request{Method: "GET", URL: page}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Do past the caller's deadline = %v", err)
	}
}

func TestDialAddrs_OnlyPublicAddresses(t *testing.T) {
	w := newWire(t, pages(nil))
	c := w.client()
	for _, addrs := range [][]netip.Addr{
		nil,
		{netip.MustParseAddr("127.0.0.1")},
		{netip.MustParseAddr(public1), netip.MustParseAddr("10.0.0.1")},
	} {
		if conn, err := c.DialAddrs(context.Background(), addrs, 80); err == nil {
			t.Errorf("DialAddrs(%v) = %v", addrs, conn)
		}
	}
	if len(w.dials()) != 0 {
		t.Errorf("dialed %v", w.dials())
	}
	conn, err := c.DialAddrs(context.Background(), []netip.Addr{netip.MustParseAddr(public1)}, 8443)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if !slices.Equal(w.dials(), []string{public1 + ":8443"}) {
		t.Errorf("dialed %v", w.dials())
	}
}

// An address that never answers gets its share of the time, not all of it.
func TestDialAddrs_Failover(t *testing.T) {
	w := newWire(t, pages(nil))
	var shares []time.Duration
	c := NewClient(Config{Resolver: w.resolver, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			return nil, errors.New("no deadline")
		}
		shares = append(shares, time.Until(deadline))
		if address != public2+":80" {
			return nil, errors.New("unreachable")
		}
		return w.dial(ctx, network, address)
	}})
	w.resolver.hosts["pub.invalid"] = []string{public1, "2606:4700:4700::1111", public2}
	_, err := c.Do(context.Background(), Request{Method: "GET", URL: page, ConnectTimeout: 9 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if len(shares) != 3 || shares[0] > 3*time.Second || shares[0] < 2*time.Second || shares[2] < 8*time.Second {
		t.Errorf("shares of the connect timeout: %v", shares)
	}

	w.down[public1+":80"], w.down[public2+":80"] = true, true
	w.resolver.hosts["pub.invalid"] = []string{public1, public2}
	if _, err := get(w.client(), page); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Errorf("Do = %v, want the dial's error", err)
	}
}

// A family that cannot be reached does not use up the time before the other
// is tried: with black-holed IPv6, curl still connects over IPv4.
func TestDialAddrs_FamiliesInTurn(t *testing.T) {
	var dialed []string
	var shares []time.Duration
	c := NewClient(Config{Dial: func(ctx context.Context, _, address string) (net.Conn, error) {
		deadline, _ := ctx.Deadline()
		dialed, shares = append(dialed, address), append(shares, time.Until(deadline))
		return nil, errors.New("unreachable")
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var addrs []netip.Addr
	for _, a := range []string{"2606:4700:4700::1111", "2606:4700:4700::1001", "2606:4700:4700::64", public1, public2} {
		addrs = append(addrs, netip.MustParseAddr(a))
	}
	_, _ = c.DialAddrs(ctx, addrs, 80)
	want := []string{
		"[2606:4700:4700::1111]:80", public1 + ":80", "[2606:4700:4700::1001]:80", public2 + ":80",
		"[2606:4700:4700::64]:80",
	}
	if !slices.Equal(dialed, want) {
		t.Errorf("dialed %v, want %v", dialed, want)
	}
	// Each gets 2 seconds when so much is left, not a fifth of the 3.
	if len(shares) == 0 || shares[0] < 1500*time.Millisecond {
		t.Errorf("shares %v", shares)
	}
}

// The dialer netguard makes refuses a socket to an address that is not public,
// whatever asked for it.
func TestControl(t *testing.T) {
	for address, ok := range map[string]bool{
		public1 + ":80": true, "[2606:4700:4700::1111]:443": true, "127.0.0.1:80": false, "[::1]:80": false,
		"10.0.0.1:80": false, "[fe80::1%lo0]:80": false, "pub.invalid:80": false, "": false,
	} {
		if err := control("tcp", address, nil); (err == nil) != ok {
			t.Errorf("control(%q) = %v", address, err)
		}
	}
	w := newWire(t, pages(nil))
	_, err := NewClient(Config{}).dial(context.Background(), "tcp", w.listener.Addr().String())
	if err == nil || !strings.Contains(err.Error(), "refusing to connect") {
		t.Errorf("the default dialer on loopback = %v", err)
	}
}

// secure is a TLS server for example.com, the name in httptest's certificate.
func secure(t *testing.T, edit func(*tls.Config)) (Config, *string) {
	t.Helper()
	var serverName string
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "secured "+r.Proto)
	}))
	s.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		serverName = h.ServerName
		return nil, nil
	}}
	edit(s.TLS)
	s.EnableHTTP2 = true
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	address := s.Listener.Addr().String()
	res := &fakeResolver{hosts: map[string][]string{"example.com": {public1}, "example.com.": {public1}, "pub.invalid": {public1}}}
	return Config{Resolver: res, RootCAs: roots, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}, &serverName
}

func TestClient_TLS(t *testing.T) {
	config, serverName := secure(t, func(*tls.Config) {})
	c := NewClient(config)
	for _, url := range []string{"https://example.com/", "https://example.com./"} {
		res, err := get(c, url)
		if err != nil || string(res.Body) != "secured HTTP/1.1" {
			t.Fatalf("%s: %+v, %v", url, res, err)
		}
		if *serverName != "example.com" {
			t.Errorf("%s: SNI %q", url, *serverName)
		}
	}
	var wrong x509.HostnameError
	if _, err := get(c, "https://pub.invalid/"); !errors.As(err, &wrong) {
		t.Errorf("another name's certificate: %v", err)
	}

	untrusted := config
	untrusted.RootCAs = x509.NewCertPool()
	var unknown x509.UnknownAuthorityError
	if _, err := get(NewClient(untrusted), "https://example.com/"); !errors.As(err, &unknown) {
		t.Errorf("an unknown authority: %v", err)
	}

	old, _ := secure(t, func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS11, tls.VersionTLS11 })
	if _, err := get(NewClient(old), "https://example.com/"); err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Errorf("TLS 1.1: %v", err)
	}

	for name, suite := range map[string]uint16{
		"ECDHE":            tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		"RSA key exchange": tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
	} {
		only, _ := secure(t, func(c *tls.Config) { c.MaxVersion, c.CipherSuites = tls.VersionTLS12, []uint16{suite} })
		if _, err := get(NewClient(only), "https://example.com/"); err != nil {
			t.Errorf("TLS 1.2, %s: %v", name, err)
		}
	}

	// A certificate names a host without the dot of the root.
	if got := c.tlsConfig("example.com.").ServerName; got != "example.com" {
		t.Errorf("server name %q", got)
	}
}

func TestCheckURL(t *testing.T) {
	w := newWire(t, pages(nil))
	w.resolver.hosts["-a.invalid"] = []string{public1}
	c := w.client()
	// parse_url skips space before a port.
	for _, u := range []string{"http://pub.invalid/x y{}", "http://pub.invalid: 1", "HTTPS://pub.invalid:8443", "http://u:p@93.184.215.14/", "http://[2606:4700:4700::1111]/"} {
		if err := c.CheckURL(context.Background(), u); err != nil {
			t.Errorf("CheckURL(%q) = %v", u, err)
		}
	}
	for _, u := range []string{
		"", "pub.invalid", "ftp://pub.invalid/", "http://", "http:x", "//pub.invalid/", "http://-a.invalid/",
		"http://priv.invalid/", "http://127.0.0.1/", "http://unknown.invalid/", "http://pub.invalid:99999/",
	} {
		if err := c.CheckURL(context.Background(), u); !errors.Is(err, ErrNotPublic) {
			t.Errorf("CheckURL(%q) = %v", u, err)
		}
	}
	if len(w.dials()) != 0 {
		t.Errorf("dialed %v", w.dials())
	}
	addrs, err := c.Resolve(context.Background(), "pub.invalid")
	if err != nil || len(addrs) != 1 {
		t.Errorf("Resolve = %v, %v", addrs, err)
	}
}

// What a hop refuses before it sends anything.
func TestClient_Refused(t *testing.T) {
	w := newWire(t, pages(nil))
	w.resolver.hosts["example.com"] = []string{public1}
	c := w.client()
	for u, want := range map[string]error{
		"": ErrNotPublic, "not a url": ErrNotPublic, "pub.invalid": ErrNotPublic, "/pub.invalid": ErrNotPublic,
		"ftp://pub.invalid/": ErrNotPublic, "http://priv.invalid/": ErrNotPublic, "http://": ErrBadURL,
		"http://pub.invalid:65536/": ErrBadURL, "http://h h/": ErrBadURL, "http://[example.com]/": ErrBadURL,
		"http://[93.184.215.14]/": ErrBadURL, "http://a%00b:c@pub.invalid/": ErrBadURL,
	} {
		if _, err := get(c, u); !errors.Is(err, want) {
			t.Errorf("Do(%q) = %v, want %v", u, err, want)
		}
	}
	if len(w.dials()) != 0 {
		t.Errorf("dialed %v", w.dials())
	}
	if NewClient(Config{}).resolver != Resolver(net.DefaultResolver) {
		t.Error("the default resolver is the system's")
	}
}

func FuzzParseTarget(f *testing.F) {
	for _, s := range []string{
		"http://example.com", "http://u:p@h:8080/a/../b?c#d", "https://[::1]:443/", "//h/x", "x", "?q", "http:x",
		"http://%31%32%37.0.0.1/", "http://h/%zz é", ":80", "////x", "http://a@b@h/",
	} {
		f.Add(s, "../y?z")
	}
	f.Fuzz(func(t *testing.T, in, location string) {
		base, err := parseTarget(in)
		if err != nil {
			return
		}
		if ref, err := parseTarget(location); err == nil {
			base = resolveTarget(base, ref)
		}
		if (base.scheme != "http" && base.scheme != "https") || base.host == "" {
			return
		}
		u, err := base.request()
		if err != nil {
			t.Fatalf("%q then %q: %v", in, location, err)
		}
		// The bytes net/http writes are the ones netguard made.
		line := u.RequestURI()
		if !strings.HasPrefix(line, "/") || strings.ContainsAny(line, " \r\n\t\x00") {
			t.Fatalf("%q then %q: request line %q", in, location, line)
		}
		if want := wirePath(base.path); u.EscapedPath() != want {
			t.Fatalf("%q then %q: path %q, want %q", in, location, u.EscapedPath(), want)
		}
		if _, err := url.ParseRequestURI(line); err != nil {
			t.Fatalf("%q then %q: %v", in, location, err)
		}
	})
}

// The probe's limits, read where they arrive: the lookup gets the hop's
// deadline, the dial the connection's.
func TestProbe_Timeouts(t *testing.T) {
	d := &deadlines{}
	c := NewClient(Config{Resolver: d, Dial: d.dial})
	if _, err := c.Probe(context.Background(), page); err == nil {
		t.Fatal("want the dial's error")
	}
	d.want(t, 5*time.Second, 3*time.Second)
}

type deadlines struct{ lookup, connect time.Duration }

func (d *deadlines) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	deadline, _ := ctx.Deadline()
	d.lookup = time.Until(deadline)
	return []netip.Addr{netip.MustParseAddr(public1)}, nil
}

func (d *deadlines) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	deadline, _ := ctx.Deadline()
	d.connect = time.Until(deadline)
	return nil, errors.New("unreachable")
}

func (d *deadlines) want(t *testing.T, lookup, connect time.Duration) {
	t.Helper()
	if d.lookup > lookup || d.lookup < lookup-time.Second || d.connect > connect || d.connect < connect-time.Second {
		t.Errorf("limits %s and %s, want %s and %s", d.lookup, d.connect, lookup, connect)
	}
}

// emptyBlocks is raw deflate that holds nothing: n empty stored blocks,
// without the last one.
func emptyBlocks(n int) string { return strings.Repeat("\x00\x00\x00\xff\xff", n) }

const (
	lastBlock  = "\x01\x00\x00\xff\xff"
	gzipHeader = "\x1f\x8b\x08\x00\x00\x00\x00\x00\x00\xff"
)

// counted is a context that is canceled once its Err was asked for n times.
type counted struct {
	context.Context
	n int
}

func (c *counted) Err() error {
	if c.n--; c.n < 0 {
		return context.Canceled
	}
	return nil
}

// Every layer checks for itself: here the whole body arrives at once and the
// work is all between the layers.
func TestReadBody_StopsBetweenLayers(t *testing.T) {
	// A gzip stream of nothing, whose empty CRC and length are zeros.
	wire := gzipped(gzipHeader + emptyBlocks(1<<18) + lastBlock + strings.Repeat("\x00", 8))
	if len(wire) > 4096 {
		t.Fatalf("%d bytes on the wire, want one read's worth", len(wire))
	}
	codings := []string{"gzip", "gzip"}
	if out, err := readBody(context.Background(), strings.NewReader(wire), codings, MaxBodyBytes); err != nil || len(out) != 0 {
		t.Fatalf("readBody = %d bytes, %v", len(out), err)
	}
	ctx := &counted{Context: context.Background(), n: 5}
	if _, err := readBody(ctx, strings.NewReader(wire), codings, MaxBodyBytes); !errors.Is(err, context.Canceled) {
		t.Errorf("readBody after the context ended = %v", err)
	}
}

// flushed is s compressed on its own, ending on a byte and not the stream.
func flushed(s string) []byte {
	var b bytes.Buffer
	z, _ := flate.NewWriter(&b, flate.BestCompression)
	_, _ = io.WriteString(z, s)
	_ = z.Flush()
	return b.Bytes()
}

// A KiB or two that takes seconds to decode stops at the hop's timeout, long
// after the last byte arrived.
func TestClient_TimeoutBoundsDecoding(t *testing.T) {
	// 160 MB of empty blocks in a gzip stream of nothing, sent as the same
	// compressed piece over and over.
	chunk := flushed(emptyBlocks(1 << 14))
	var wire strings.Builder
	wire.Write(flushed(gzipHeader))
	for range 2000 {
		wire.Write(chunk)
	}
	wire.Write(flushed(lastBlock + strings.Repeat("\x00", 8)))
	wire.WriteString(deflated(""))
	// Compressed once more, the whole body arrives in the first read, so the
	// connection's own deadline cannot end the decoding.
	body := deflated(wire.String())
	if len(body) > 3000 {
		t.Fatalf("%d bytes on the wire, want one read's worth", len(body))
	}
	w := newWire(t, pages(map[string]string{"/nested": answer("200 OK", body, "Content-Encoding: gzip, deflate, deflate")}))

	start := time.Now()
	_, err := w.client().Do(context.Background(), Request{Method: "GET", URL: "http://pub.invalid/nested", Timeout: 250 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Errorf("Do = %v after %s", err, time.Since(start))
	}
}

// What a server sends unasked is not read, so net/http prints none of it
// through the standard logger.
func TestClient_NothingReachesTheStandardLogger(t *testing.T) {
	var mu sync.Mutex
	var printed strings.Builder
	old := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return printed.Write(p)
	}))
	defer log.SetOutput(old)

	w := newWire(t, func(head []string) string {
		if strings.HasPrefix(head[0], "HEAD ") {
			return answer("200 OK", "UNASKED") + stray
		}
		return answer("200 OK", "ab") + "UNASKED" + hold
	})
	c := w.client()
	for range 5 {
		if status, err := c.Probe(context.Background(), page); status != 200 || err != nil {
			t.Fatalf("Probe = %d, %v", status, err)
		}
		if _, err := get(c, page); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	// Only the server's words: another test's server may still be logging.
	if strings.Contains(printed.String(), "UNASKED") {
		t.Errorf("printed %q", printed.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
