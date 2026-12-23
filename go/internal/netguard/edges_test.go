package netguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"
)

// A name may hold any visible ASCII character but ":" and "%", and no other
// byte: "!" and "~" are the first and last of them.
func TestResolvePublic_NameBytes(t *testing.T) {
	res := &fakeResolver{hosts: map[string][]string{}}
	for _, host := range []string{"a!b.invalid", "a~.invalid", "a b.invalid", "a\x7f.invalid", "a\x1f.invalid", "é.invalid"} {
		res.hosts[host] = []string{public1}
	}
	for host := range res.hosts {
		_, err := ResolvePublic(context.Background(), res, host)
		if ok := host == "a!b.invalid" || host == "a~.invalid"; (err == nil) != ok {
			t.Errorf("%q: %v", host, err)
		}
	}
}

// glibc's inet_aton, at the edges of its parts.
func TestInetAton_Edges(t *testing.T) {
	for in, want := range map[string]string{
		"1.2.3.4": "1.2.3.4", "1.2.3.4.5": "", "255.255.255.255": "255.255.255.255", "4294967295": "255.255.255.255",
		"4294967296": "", "256.0.0.1": "", "255.0.0.1": "255.0.0.1", "1.256.0.1": "", "1.2.3.255": "1.2.3.255",
		"1.2.3.256": "", "1.2.65535": "1.2.255.255", "1.2.65536": "", "1.16777215": "1.255.255.255",
		"1.16777216": "", "08": "", "010": "0.0.0.8", "0": "0.0.0.0", "1..1": "", "1.a": "", "1.2.3.4.0": "",
	} {
		a, ok := inetAton(in)
		if ok != (want != "") || ok && a.String() != want {
			t.Errorf("inetAton(%q) = %v, %v; want %q", in, a, ok, want)
		}
	}
}

func TestNumericHost_Shapes(t *testing.T) {
	for in, want := range map[string]bool{
		"1.2.3.4": true, "0x1.2.3.4": true, "1.2.3.4.5": false, "1..2": false, "0x": false, "08": false, "07": true,
		"a.1": false,
	} {
		if got := numericIPv4Shape(in); got != want {
			t.Errorf("numericIPv4Shape(%q) = %v", in, got)
		}
	}
	// Guzzle's isIpAddressOrNumericHost: no cookie domain covers these.
	for in, want := range map[string]bool{
		"127.0.0.1": true, "127.0.0.1.": true, "[::1]": true, "::1": true, "x.1": true, "1.x": false, "0x7f.1": true, "[x.1]": true,
		"[12": false, "12]": false, "example.com": false, "a.": false,
	} {
		if got := isNumericHost(in); got != want {
			t.Errorf("isNumericHost(%q) = %v", in, got)
		}
	}
}

// Dates strtotime reads otherwise or not at all are left as no date (D95),
// and a cookie name holds no control character.
func TestCookies_WhatIsNotRead(t *testing.T) {
	for in, want := range map[string]bool{
		"31 Aug 2000": true, "32 Aug 2000": false, "0 Aug 2000": false, "1 Aug 2000 24:59:60": true,
		"1 Aug 2000 25:00": false, "1 Aug 2000 00:60": false, "1 Aug 2000 00:00:61": false, "1 Foo 2000": false,
	} {
		if _, ok := cookieTime(in); ok != want {
			t.Errorf("cookieTime(%q) read: %v", in, ok)
		}
	}
	for name, want := range map[string]bool{"a!": true, "a~": true, "a\x1f": false, "a\x7f": false, "a ": false} {
		var jar cookieJar
		if got := jar.set(cookie{name: name, value: "1", domain: "h", path: "/"}); got != want {
			t.Errorf("a cookie named %q taken: %v", name, got)
		}
	}
}

// More addresses of one family than of the other are all dialed, and each of
// two gets half of the time.
func TestDialAddrs_UnevenFamilies(t *testing.T) {
	var dialed []string
	var shares []time.Duration
	c := NewClient(Config{Dial: func(ctx context.Context, _, address string) (net.Conn, error) {
		deadline, _ := ctx.Deadline()
		dialed, shares = append(dialed, address), append(shares, time.Until(deadline))
		return nil, errors.New("unreachable")
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addrs := []netip.Addr{netip.MustParseAddr(public1), netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("2606:4700:4700::1001")}
	_, _ = c.DialAddrs(ctx, addrs, 80)
	want := []string{public1 + ":80", "[2606:4700:4700::1111]:80", "[2606:4700:4700::1001]:80"}
	if !slices.Equal(dialed, want) {
		t.Fatalf("dialed %v, want %v", dialed, want)
	}
	dialed, shares = nil, nil
	_, _ = c.DialAddrs(ctx, addrs[:2], 80)
	if len(shares) != 2 || shares[0] > 6*time.Second || shares[1] < 8*time.Second {
		t.Errorf("shares of 10 seconds between two: %v", shares)
	}
	// Two seconds at least, and no more when the others' shares are smaller.
	dialed, shares = nil, nil
	short, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_, _ = c.DialAddrs(short, addrs, 80)
	if len(shares) != 3 || shares[0] > 2500*time.Millisecond {
		t.Errorf("the first share of 3 seconds among three: %v", shares)
	}
}

// The port dialed: the URL's, 0 included, or the scheme's.
func TestClient_DialedPort(t *testing.T) {
	for url, want := range map[string]string{
		"http://pub.invalid/":     ":80",
		"https://pub.invalid/":    ":443",
		"http://pub.invalid:0/":   ":0",
		"http://pub.invalid:81/":  ":81",
		"https://pub.invalid:80/": ":80",
	} {
		var dialed []string
		c := NewClient(Config{Resolver: &fakeResolver{hosts: map[string][]string{"pub.invalid": {public1}}},
			Dial: func(_ context.Context, _, address string) (net.Conn, error) {
				dialed = append(dialed, address)
				return nil, errors.New("unreachable")
			}})
		_, _ = get(c, url)
		if !slices.Equal(dialed, []string{public1 + want}) {
			t.Errorf("%s dialed %v", url, dialed)
		}
	}
	u, err := (target{scheme: "http", host: "h", port: 0}).request()
	if err != nil || u.Host != "h:0" {
		t.Errorf("port 0 is sent as %v, %v", u, err)
	}
}

func TestClient_Limits(t *testing.T) {
	// header is a response of 200 whose header lines come to size bytes.
	header := func(size int) string {
		out := "HTTP/1.1 200 OK\r\n"
		for i := 0; size > 0; i++ {
			name := "X-" + strings.Repeat("a", i+1) + ": "
			n := min(size, 90<<10)
			out += name + strings.Repeat("v", n-len(name)-2) + "\r\n"
			size -= n
		}
		return out + "Content-Length: 0\r\n\r\n"
	}
	w := newWire(t, pages(map[string]string{
		"/two": answer("200 OK", "ab"), "/under": answer("200 OK", "a"),
		"/fits": header(299<<10 + 500), "/over": header(300<<10 + 600),
	}))
	do := func(path string, limit int64) error {
		_, err := w.client().Do(context.Background(), Request{Method: "GET", URL: "http://pub.invalid" + path, Timeout: 5 * time.Second, MaxBody: limit})
		return err
	}
	if err := do("/two", 1); !errors.Is(err, ErrTooLarge) {
		t.Errorf("two bytes under a limit of one: %v", err)
	}
	if err := do("/under", 1); err != nil {
		t.Errorf("one byte under a limit of one: %v", err)
	}
	if err := do("/fits", 0); err != nil {
		t.Errorf("headers under 300 KiB: %v", err)
	}
	if err := do("/over", 0); err == nil {
		t.Error("headers over 300 KiB were taken")
	}
}

// libcurl's limits on a status line and on headers, and the characters of a
// header's name.
func TestUsable_Limits(t *testing.T) {
	status := func(major, minor, length int) *http.Response {
		return &http.Response{ProtoMajor: major, ProtoMinor: minor, Status: strings.Repeat("2", length)}
	}
	for i, c := range []struct {
		resp *http.Response
		ok   bool
	}{
		{status(1, 1, 100<<10), true}, {status(1, 1, 100<<10+1), false}, {status(0, 1, 3), false},
		{status(1, 2, 3), false}, {status(2, 2, 3), true}, {status(3, 0, 3), true},
	} {
		if usableStatusLine(c.resp) != c.ok {
			t.Errorf("status line %d: want %v", i, c.ok)
		}
	}
	many := func(n int) http.Header { return http.Header{"X": make([]string, n)} }
	long := func(n int) http.Header { return http.Header{"X": {strings.Repeat("v", n-1)}} }
	for name, c := range map[string]struct {
		h  http.Header
		ok bool
	}{
		"5000 fields": {many(5000), true}, "5001 fields": {many(5001), false},
		"a line of 100 KiB": {long(100 << 10), true}, "one byte more": {long(100<<10 + 1), false},
		"the first of the token characters": {http.Header{"!": {""}}, true},
		"a space":                           {http.Header{"a b": {""}}, false},
	} {
		if usableHeader(c.h) != c.ok {
			t.Errorf("%s: want %v", name, c.ok)
		}
	}
	if got := shortened(strings.Repeat("a", 300)); len(got) != 200 {
		t.Errorf("shortened to %d", len(got))
	}
}

// A response whose body is not wanted still has its connection closed.
func TestClient_StatusOnlyCloses(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	closed := make(chan struct{})
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		for line := ""; line != "\r\n"; {
			if line, err = r.ReadString('\n'); err != nil {
				return
			}
		}
		_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nab"))
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := r.ReadByte(); errors.Is(err, io.EOF) {
			close(closed)
		}
	}()
	res := &fakeResolver{hosts: map[string][]string{"pub.invalid": {public1}}}
	c := NewClient(Config{Resolver: res, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, l.Addr().String())
	}})
	if _, err := c.Do(context.Background(), Request{Method: "GET", URL: "http://pub.invalid/", StatusOnly: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the connection was left open")
	}
}

// cutReader gives its bytes and then fails, as a connection cut before the
// end of the body does.
type cutReader struct {
	data []byte
	err  error
}

func (c *cutReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		err := c.err
		c.err = io.EOF
		return 0, err
	}
	n := copy(p, c.data)
	c.data = c.data[n:]
	return n, nil
}

func TestReadBody_Edges(t *testing.T) {
	read := func(body io.Reader, codings ...string) (string, error) {
		out, err := readBody(context.Background(), body, codings, MaxBodyBytes)
		return string(out), err
	}
	if out, err := read(strings.NewReader("x")); out != "x" || err != nil {
		t.Errorf("a body of one byte: %q, %v", out, err)
	}
	if _, err := read(strings.NewReader(gzipped("ab")+"x"), "gzip"); !errors.Is(err, ErrEncoding) {
		t.Errorf("one byte after the stream: %v", err)
	}
	// Cut on the wire is not a stream that stops early in a whole body.
	whole := gzipped(strings.Repeat("abc", 100))
	for _, at := range []int{5, len(whole) - 5} {
		if _, err := read(&cutReader{[]byte(whole[:at]), io.ErrUnexpectedEOF}, "gzip"); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("a connection cut after %d bytes: %v", at, err)
		}
	}
}

// Once a body or the context has failed, it stays failed.
func TestReaders_StayFailed(t *testing.T) {
	boom := errors.New("boom")
	w := &wireReader{r: &cutReader{nil, boom}}
	for range 2 {
		if n, err := w.Read(make([]byte, 4)); n != 0 || err != boom {
			t.Errorf("wire: %d, %v", n, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n, err := (ctxReader{ctx, strings.NewReader("abc")}).Read(make([]byte, 4)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("ended: %d, %v", n, err)
	}
}

// A zlib header (RFC 1950): method 8, a window of at most 32 KiB, and the two
// bytes a multiple of 31.
func TestIsZlib(t *testing.T) {
	for head, want := range map[string]bool{
		"\x78\x01": true, "\x78\x9c": true, "\x08\x1d": true, "\x68\x05": true,
		"\x88\x1c": false, "\x77\x09": false, "\x79\x18": false, "\x78\x02": false, "ab": false,
		// Too little to tell.
		"\x78": true,
	} {
		if got := isZlib(bufio.NewReader(bytes.NewReader([]byte(head)))); got != want {
			t.Errorf("isZlib(% x) = %v", head, got)
		}
	}
}

func TestPaths_DotSegments(t *testing.T) {
	// UriResolver::removeDotSegments.
	for in, want := range map[string]string{
		"a/../b": "b", "a/..": "", "..": "", "/..": "/", "/a/..": "/", "a/.": "a/", "../a": "a",
	} {
		if got := removeDotSegments(in); got != want {
			t.Errorf("removeDotSegments(%q) = %q, want %q", in, got, want)
		}
	}
	// What libcurl sends.
	for in, want := range map[string]string{
		"/a/.": "/a/", "/a/..": "/", "/..": "/", "/x/%2e%2E/y": "/y", "/%ff": "/%FF", "/a%2e": "/a%2E",
		"/a/b/../c": "/a/c",
	} {
		if got := wirePath(in); got != want {
			t.Errorf("wirePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// An escape in a name or password is taken whole.
func TestValidURL_AfterAnEscape(t *testing.T) {
	for in, want := range map[string]bool{
		"http://%41@h.invalid/": true, `http://%41"@h.invalid/`: false, "http://%41a@h.invalid/": true,
	} {
		if got := ValidURL(in); got != want {
			t.Errorf("ValidURL(%q) = %v", in, got)
		}
	}
}

// Uri::parse's prefix: a scheme, "://" and a bracketed host holding no
// delimiter, space or control character, then a port or what starts a path,
// a query or a fragment.
func TestCutIPv6Prefix(t *testing.T) {
	for in, want := range map[string]struct {
		prefix, rest string
		ok           bool
	}{
		"a://[::1]":          {"a://[::1]", "", true},
		"h.+-9://[x]:12/p":   {"h.+-9://[x]", ":12/p", true},
		"a://[!~]?q":         {"a://[!~]", "?q", true},
		"a://[\x80]#f":       {"a://[\x80]", "#f", true},
		"a://[x]y":           {"a://[x]", "y", false},
		"a://[ ]":            {"", "a://[ ]", true},
		"a://[\x7f]":         {"", "a://[\x7f]", true},
		"a://[]":             {"", "a://[]", true},
		"a://[x/]":           {"", "a://[x/]", true},
		"://[::1]":           {"", "://[::1]", true},
		"?://[::1]":          {"", "?://[::1]", true},
		"abc":                {"", "abc", true},
		"http://example.com": {"", "http://example.com", true},
	} {
		prefix, rest, ok := cutIPv6Prefix(in)
		if prefix != want.prefix || rest != want.rest || ok != want.ok {
			t.Errorf("cutIPv6Prefix(%q) = %q, %q, %v", in, prefix, rest, ok)
		}
	}
}

// Uri::assertValidHost.
func TestValidHost(t *testing.T) {
	for in, want := range map[string]bool{
		"": true, "a!": true, "[::1]": true, "a b": false, "a\x7f": false, "a\x00": false,
		"a/": false, "a?": false, "a#": false, "a@": false, "a\\": false,
	} {
		if got := validHost(in); got != want {
			t.Errorf("validHost(%q) = %v", in, got)
		}
	}
}

// Escapes are upper-cased where they stand, also one that ends a path as long
// as its buffer.
func TestWirePath_AnEscapeAtTheEnd(t *testing.T) {
	long := "/" + strings.Repeat("a", 60)
	if got := wirePath(long + "%4a"); got != long+"%4A" {
		t.Errorf("%q", got)
	}
}
