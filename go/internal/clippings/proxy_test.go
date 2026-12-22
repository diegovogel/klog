package clippings

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/netguard"
)

// wire is the network behind a proxy under test: netguard over a resolver
// that knows a few names, and a dialer that reaches one local server for
// every public address.
type wire struct {
	*netguard.Client
	server string // where connections really go

	mu     sync.Mutex
	hosts  map[string][]netip.Addr
	down   map[string]bool
	dialed []string
}

// Addresses netguard lets through.
const (
	publicAddr4  = "93.184.215.14"
	publicAddr6  = "2606:2800:21f:cb07:6820:80da:af6b:8b2c"
	publicAddr4b = "93.184.215.15"
)

func newWire(t *testing.T, handler http.HandlerFunc) *wire {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	w := &wire{server: server.Listener.Addr().String(), hosts: map[string][]netip.Addr{}, down: map[string]bool{}}
	w.set("example.com", publicAddr4)
	w.set("localhost", "::1", "127.0.0.1")
	w.Client = netguard.NewClient(netguard.Config{Resolver: w, Dial: w.dialTo})
	return w
}

func (w *wire) set(host string, addrs ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.hosts[host] = nil
	for _, a := range addrs {
		w.hosts[host] = append(w.hosts[host], netip.MustParseAddr(a))
	}
}

func (w *wire) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if a, ok := w.hosts[host]; ok {
		return slices.Clone(a), nil
	}
	return nil, errors.New("no such host")
}

func (w *wire) dialTo(ctx context.Context, network, address string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.dialed = append(w.dialed, address)
	down := w.down[ap.Addr().String()]
	w.mu.Unlock()
	if down {
		return nil, errors.New("connection refused")
	}
	return (&net.Dialer{}).DialContext(ctx, network, w.server)
}

func (w *wire) dials() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.dialed)
}

func newProxy(t *testing.T, w *wire) *captureProxy {
	t.Helper()
	p, err := startProxy(w)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// throughProxy sends bytes to the proxy and returns everything it answers
// until it closes the connection.
func throughProxy(t *testing.T, p *captureProxy, request string) string {
	t.Helper()
	conn, err := net.Dial("tcp", p.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	// The end of what is sent, which a tunnel passes on.
	_ = conn.(*net.TCPConn).CloseWrite()
	reply, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("after %q: %v", reply, err)
	}
	return string(reply)
}

func get(url string, headers ...string) string {
	host := strings.TrimPrefix(url, "http://")
	host, _, _ = strings.Cut(host, "/")
	return "GET " + url + " HTTP/1.1\r\nHost: " + host + "\r\n" + strings.Join(headers, "") + "Connection: close\r\n\r\n"
}

func connect(authority string) string {
	return "CONNECT " + authority + " HTTP/1.1\r\nHost: " + authority + "\r\n\r\n"
}

func hosts(refusals []refusal) []string {
	var out []string
	for _, r := range refusals {
		out = append(out, r.Host)
	}
	return out
}

func internalPage(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, "internal secret")
}

func TestScreenshotProxy_ScreenshotProxy_RefusesEveryNonPublicHostByTunnelOrPlainRequestAndReportsIt(t *testing.T) {
	// tests/Datasets/NonPublicHosts.php.
	for name, host := range map[string]string{
		"loopback": "127.0.0.1", "localhost": "localhost", "private": "10.1.2.3",
		"link-local cloud metadata":               "169.254.169.254",
		"shared address space, used by Tailscale": "100.64.0.1",
		"benchmarking":                            "198.18.0.1",
		"documentation":                           "192.0.2.10",
		"multicast":                               "224.0.0.1",
		"unspecified":                             "0.0.0.0",
		"IPv6 loopback":                           "[::1]",
		"IPv6 unique local":                       "[fd00::1]",
		"IPv4-mapped loopback":                    "[::ffff:127.0.0.1]",
		"IPv4-mapped loopback in hex":             "[::ffff:7f00:1]",
		"IPv4-translated loopback":                "[::ffff:0:7f00:1]",
		"NAT64 loopback":                          "[64:ff9b::7f00:1]",
		"6to4 loopback":                           "[2002:7f00:1::]",
		"IPv6 documentation":                      "[2001:db8::1]",
		"IPv6 discard":                            "[100::1]",
		"IPv6 multicast":                          "[ff02::1]",
		"IETF protocol assignments, used for cloud metadata": "192.0.0.192",
		"IPv6 documentation, the second prefix":              "[3fff::1]",
		"IPv6 segment routing":                               "[5f00::1]",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWire(t, internalPage)
			p := newProxy(t, w)
			authority := host + ":8099"
			for _, request := range []string{connect(authority), get("http://" + authority + "/")} {
				if reply := throughProxy(t, p, request); !strings.HasPrefix(reply, "HTTP/1.1 403") {
					t.Errorf("%q got %q", request, reply)
				}
			}
			if got := hosts(p.Refusals()); !slices.Equal(got, []string{authority, authority}) {
				t.Errorf("refusals %q", got)
			}
			if d := w.dials(); len(d) != 0 {
				t.Errorf("connected to %q", d)
			}
		})
	}
}

// TestProxy_RefusesANameWithOneAddressThatIsNotPublic, a name it cannot look
// up, another scheme, and a tunnel with no usable port.
func TestProxy_RefusesANameWithOneAddressThatIsNotPublic(t *testing.T) {
	w := newWire(t, internalPage)
	w.set("half.example", publicAddr4, "10.0.0.1")
	p := newProxy(t, w)
	for _, c := range []struct{ request, refused string }{
		{get("http://half.example/"), "half.example"},
		{connect("half.example:443"), "half.example:443"},
		{get("http://unknown.example:81/x"), "unknown.example:81"},
		{get("http://Unknown.EXAMPLE:80/"), "unknown.example"},
		{"GET https://example.com:443/ HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n", "example.com"},
		{"GET ftp://example.com/ HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n", "example.com"},
		{connect("example.com:0"), "example.com:0"},
		{connect("example.com:65536"), "example.com:65536"},
		{connect("example.com"), "example.com"},
	} {
		before := len(p.Refusals())
		reply := throughProxy(t, p, c.request)
		if !strings.HasPrefix(reply, "HTTP/1.1 403") {
			t.Errorf("%q got %q", c.request, reply)
		}
		if got := hosts(p.Refusals())[before:]; !slices.Equal(got, []string{c.refused}) {
			t.Errorf("%q reported %q", c.request, got)
		}
		if strings.HasPrefix(c.request, "GET") && !strings.HasSuffix(reply, "Refused: not a public address") {
			t.Errorf("%q got %q", c.request, reply)
		}
	}
	// The browser's calls to the account server it was given are refused
	// without a report, which would blame them on the page.
	before := len(p.Refusals())
	if reply := throughProxy(t, p, connect(accountsSink+":443")); !strings.HasPrefix(reply, "HTTP/1.1 403") {
		t.Errorf("the browser's own call got %q", reply)
	}
	if got := p.Refusals()[before:]; len(got) != 0 {
		t.Errorf("reported %+v", got)
	}
	// It calls over https only, so a plain request or another port for that
	// name is a page's.
	for _, request := range []string{get("http://"+accountsSink+"/x", "Accept: text/html\r\n"), connect(accountsSink + ":80")} {
		before := len(p.Refusals())
		throughProxy(t, p, request)
		if got := p.Refusals()[before:]; len(got) != 1 || !strings.HasPrefix(got[0].Host, accountsSink) ||
			got[0].Document != strings.HasPrefix(request, "GET") {
			t.Errorf("%q reported %+v", request, got)
		}
	}
	if d := w.dials(); len(d) != 0 {
		t.Errorf("connected to %q", d)
	}
	// Not a proxy request at all.
	if reply := throughProxy(t, p, "GET /path HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n"); !strings.HasPrefix(reply, "HTTP/1.1 400") {
		t.Errorf("an origin-form request got %q", reply)
	}
}

func TestScreenshotProxy_ScreenshotProxy_PassesRequestsToAnAddressTheListAllowsByTunnelOrPlainRequest(t *testing.T) {
	w := newWire(t, internalPage)
	p := newProxy(t, w)
	reply := throughProxy(t, p, get("http://example.com/"))
	if !strings.HasPrefix(reply, "HTTP/1.1 200") || !strings.HasSuffix(reply, "internal secret") {
		t.Errorf("plain: %q", reply)
	}
	// The request inside the tunnel is sent with the CONNECT, before the
	// answer to it.
	reply = throughProxy(t, p, connect("example.com:8080")+
		"GET / HTTP/1.1\r\nHost: example.com\r\nConnection: close\r\n\r\n")
	if !strings.HasPrefix(reply, "HTTP/1.1 200 Connection Established\r\n\r\nHTTP/1.1 200") || !strings.HasSuffix(reply, "internal secret") {
		t.Errorf("tunnel: %q", reply)
	}
	if got := w.dials(); !slices.Equal(got, []string{publicAddr4 + ":80", publicAddr4 + ":8080"}) {
		t.Errorf("connected to %q", got)
	}
	if r := p.Refusals(); len(r) != 0 {
		t.Errorf("refusals %+v", r)
	}
}

func TestScreenshotProxy_ScreenshotProxy_TriesEveryAddressAHostResolvesToNotOnlyTheFirst(t *testing.T) {
	w := newWire(t, internalPage)
	w.set("two.example", publicAddr6, publicAddr4b)
	w.down[publicAddr6] = true
	p := newProxy(t, w)
	for _, request := range []string{
		get("http://two.example/"),
		connect("two.example:80") + "GET / HTTP/1.1\r\nHost: two.example\r\nConnection: close\r\n\r\n",
	} {
		if reply := throughProxy(t, p, request); !strings.HasSuffix(reply, "internal secret") {
			t.Errorf("%q got %q", request, reply)
		}
	}
	want := []string{"[" + publicAddr6 + "]:80", publicAddr4b + ":80", "[" + publicAddr6 + "]:80", publicAddr4b + ":80"}
	if got := w.dials(); !slices.Equal(got, want) {
		t.Errorf("connected to %q", got)
	}
}

func TestScreenshotProxy_ScreenshotProxy_ReportsARefusedPageOrFrameAsADocumentAndAnythingElseNot(t *testing.T) {
	p := newProxy(t, newWire(t, internalPage))
	throughProxy(t, p, get("http://127.0.0.1:1/page", "Accept: text/html,application/xhtml+xml,*/*;q=0.8\r\n"))
	throughProxy(t, p, get("http://127.0.0.1:2/pixel.png", "Accept: image/avif,image/webp,*/*;q=0.8\r\n"))
	throughProxy(t, p, connect("127.0.0.1:3"))
	want := []refusal{{"127.0.0.1:1", true}, {"127.0.0.1:2", false}, {"127.0.0.1:3", false}}
	if got := p.Refusals(); !slices.Equal(got, want) {
		t.Errorf("refusals %+v", got)
	}
}

// A page that floods the proxy with refused requests cannot fill the memory, nor
// hide a page or frame that is refused after them.
func TestProxy_KeepsABoundedListOfRefusals(t *testing.T) {
	p := newProxy(t, newWire(t, internalPage))
	throughProxy(t, p, connect("127.0.0.1"+strings.Repeat("9", 5000)+":1"))
	for i := range maxRefusals + 50 {
		throughProxy(t, p, connect(fmt.Sprintf("127.0.0.1:%d", i+1)))
	}
	throughProxy(t, p, get("http://127.0.0.1:1/frame", "Accept: text/html\r\n"))
	got := p.Refusals()
	if len(got) != maxRefusals+1 {
		t.Fatalf("%d refusals kept", len(got))
	}
	if len(got[0].Host) != maxRefusedHost {
		t.Errorf("a host of %d bytes kept", len(got[0].Host))
	}
	if last := got[maxRefusals]; last != (refusal{"127.0.0.1:1", true}) {
		t.Errorf("the last is %+v", last)
	}
}

func TestScreenshotProxy_ScreenshotProxy_StopsWhenAsked(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	w := newWire(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "started")
		_ = http.NewResponseController(w).Flush()
		<-release
	})
	p, err := startProxy(w)
	if err != nil {
		t.Fatal(err)
	}
	// An open plain request and an open tunnel, both waiting on their server.
	open := func(request, until string) net.Conn {
		conn, err := net.Dial("tcp", p.URL())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(conn, request); err != nil {
			t.Fatal(err)
		}
		// What the server sent so far arrives, though it has not finished.
		var got []byte
		buf := make([]byte, 512)
		for !strings.Contains(string(got), until) {
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("after %q: %v", got, err)
			}
			got = append(got, buf[:n]...)
		}
		return conn
	}
	plain := open(get("http://example.com/"), "started")
	tunnel := open(connect("example.com:80")+"GET / HTTP/1.1\r\nHost: example.com\r\n\r\n", "started")
	idle := open(connect("example.com:81"), "Established\r\n\r\n")

	closed := make(chan struct{})
	go func() {
		p.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	for name, conn := range map[string]net.Conn{"plain": plain, "tunnel": tunnel, "idle tunnel": idle} {
		if _, err := io.ReadAll(conn); err != nil && errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the %s connection stayed open: %v", name, err)
		}
		if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
			t.Errorf("the %s connection stayed open", name)
		}
	}
	if conn, err := net.DialTimeout("tcp", p.URL(), time.Second); err == nil {
		conn.Close()
		t.Error("it still listens")
	}
}

// TestProxy_ForwardsWhatItWasGivenAndAddsNothing, both ways.
func TestProxy_ForwardsWhatItWasGivenAndAddsNothing(t *testing.T) {
	var got *http.Request
	var body string
	w := newWire(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r.Clone(context.Background()), string(b)
		w.Header()["Content-Type"] = nil
		w.Header()["Date"] = nil
		w.Header().Set("X-Seen", "yes")
		w.Header().Set("Location", "http://10.0.0.1/")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "<html>moved")
	})
	p := newProxy(t, w)
	reply := throughProxy(t, p, "POST http://example.com/a%20b?q=%C3%BC HTTP/1.1\r\nHost: other.example\r\n"+
		"Cookie: a=1\r\nProxy-Connection: keep-alive\r\nContent-Length: 4\r\nConnection: close\r\n\r\nbody")
	res, err := http.ReadResponse(bufio.NewReader(strings.NewReader(reply)), nil)
	if err != nil {
		t.Fatalf("%q: %v", reply, err)
	}
	// A redirect is the browser's to follow, through here again.
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "http://10.0.0.1/" || res.Header.Get("X-Seen") != "yes" {
		t.Errorf("answered %q", reply)
	}
	for _, name := range []string{"Content-Type", "Date"} {
		if v, ok := res.Header[name]; ok {
			t.Errorf("added %s: %q", name, v)
		}
	}
	if got.Method != "POST" || got.Host != "example.com" || got.URL.String() != "/a%20b?q=%C3%BC" || body != "body" {
		t.Errorf("the server got %s %s %s %q", got.Method, got.Host, got.URL, body)
	}
	if got.Header.Get("Cookie") != "a=1" || got.Header.Get("Proxy-Connection") != "keep-alive" {
		t.Errorf("headers %v", got.Header)
	}
	for _, name := range []string{"User-Agent", "Accept-Encoding"} {
		if v, ok := got.Header[name]; ok {
			t.Errorf("added %s: %q", name, v)
		}
	}
}

func TestProxy_AServerThatIsDownIsA502OrAClosedTunnel(t *testing.T) {
	w := newWire(t, internalPage)
	w.down[publicAddr4] = true
	p := newProxy(t, w)
	reply := throughProxy(t, p, get("http://example.com/"))
	if !strings.HasPrefix(reply, "HTTP/1.1 502") || strings.Contains(reply, "Content-Type") {
		t.Errorf("plain: %q", reply)
	}
	if reply := throughProxy(t, p, connect("example.com:443")); reply != "" {
		t.Errorf("tunnel: %q", reply)
	}
	if r := p.Refusals(); len(r) != 0 {
		t.Errorf("refusals %+v", r)
	}
}

func TestProxy_AResponseCutShortIsNotHandedOnAsWhole(t *testing.T) {
	w := newWire(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "a part")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	p := newProxy(t, w)
	reply := throughProxy(t, p, get("http://example.com/"))
	res, err := http.ReadResponse(bufio.NewReader(strings.NewReader(reply)), nil)
	if err != nil {
		t.Fatalf("%q: %v", reply, err)
	}
	if _, err := io.ReadAll(res.Body); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("reading %q gave %v", reply, err)
	}
}

// TestProxy_GivesUpOnASilentServer: one that does not answer a connect, never
// answers a request, or stops part way.
func TestProxy_GivesUpOnASilentServer(t *testing.T) {
	release := make(chan struct{})
	w := newWire(t, func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/part" {
			_, _ = io.WriteString(rw, "part")
			_ = http.NewResponseController(rw).Flush()
		}
		<-release
	})
	t.Cleanup(func() { close(release) })
	p := newProxy(t, w)
	p.idle = 300 * time.Millisecond
	if reply := throughProxy(t, p, get("http://example.com/part")); !strings.Contains(reply, "part") || strings.HasSuffix(reply, "0\r\n\r\n") {
		t.Errorf("a response that stops: %q", reply)
	}
	if reply := throughProxy(t, p, get("http://example.com/none")); !strings.HasPrefix(reply, "HTTP/1.1 502") {
		t.Errorf("a request never answered: %q", reply)
	}

	p, err := startProxy(silent{w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	p.idle = 300 * time.Millisecond
	if reply := throughProxy(t, p, connect("example.com:443")); reply != "" {
		t.Errorf("a connect that never ends: %q", reply)
	}
}

// silent is a network whose connects wait until they are given up.
type silent struct{ *wire }

func (silent) DialAddrs(ctx context.Context, _ []netip.Addr, _ uint16) (net.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestProxy_PassesNoConnectionHeaderOn(t *testing.T) {
	var got []string
	w := newWire(t, func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Values("Connection") })
	p := newProxy(t, w)
	throughProxy(t, p, get("http://example.com/", "Connection: keep-alive, X-Hop\r\n"))
	if strings.Contains(strings.Join(got, ","), "X-Hop") {
		t.Errorf("the server got %q", got)
	}
}
