package netguard

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// MaxBodyBytes is PublicHttpClient::MAX_BODY_BYTES: the most one response body
// may hold, decoded, redirect bodies included.
const MaxBodyBytes = 5 << 20

const maxRedirects = 5

var templateExpression = regexp.MustCompile(`\{[^}]+\}`)

var (
	ErrTooManyRedirects = fmt.Errorf("netguard: will not follow more than %d redirects", maxRedirects)
	ErrRedirectScheme   = errors.New("netguard: redirect to a scheme other than http and https")
	ErrBadURL           = errors.New("netguard: unusable URL")
	ErrStatus           = errors.New("netguard: unusable status line")
	ErrEncoding         = errors.New("netguard: unusable content coding")
	ErrTooLarge         = errors.New("netguard: response body too large")
)

// Config replaces what a Client reaches the network with. The zero value uses
// the system resolver, a dialer that refuses non-public addresses and the
// system certificates.
type Config struct {
	Resolver Resolver
	Dial     DialFunc
	RootCAs  *x509.CertPool
}

// Client sends requests to public addresses only.
type Client struct {
	resolver Resolver
	dial     DialFunc
	roots    *x509.CertPool
}

func NewClient(c Config) *Client {
	out := &Client{resolver: c.Resolver, dial: c.Dial, roots: c.RootCAs}
	if out.resolver == nil {
		out.resolver = net.DefaultResolver
	}
	if out.dial == nil {
		out.dial = defaultDial()
	}
	return out
}

// Resolve is ResolvePublic with the client's resolver.
func (c *Client) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	return ResolvePublic(ctx, c.resolver, host)
}

// CheckURL is PublicHttpClient::assertPublic: http or https with a host that
// resolves to public addresses only.
func (c *Client) CheckURL(ctx context.Context, rawURL string) error {
	parts, ok := parseURL(rawURL)
	if scheme := asciiLower(parts.scheme); !ok || (scheme != "http" && scheme != "https") || !parts.hasHost {
		return HostError{}
	}
	_, err := c.resolveHost(ctx, parts.host)
	return err
}

func (c *Client) resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if strings.HasPrefix(host, "-") || strings.HasPrefix(host, "+") {
		return nil, HostError{Host: host, unpinnable: true}
	}
	return c.Resolve(ctx, host)
}

// Request is one GET or HEAD.
type Request struct {
	Method, URL, UserAgent, Range string

	// StatusOnly returns the final response as soon as its headers arrive,
	// leaving its body unread. Redirect bodies are read all the same.
	StatusOnly bool

	// Timeout and ConnectTimeout are for each hop. Zero is none.
	Timeout, ConnectTimeout time.Duration

	// MaxBody lowers or raises MaxBodyBytes.
	MaxBody int64
}

// Response is the last response of a request.
type Response struct {
	Status int
	Body   []byte
}

// Do sends r as PHP's client does, following up to five redirects, and checks
// every hop before connecting to it. A status of 400 or above is not an error.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	raw := r.URL
	// Laravel strips leading slashes from a URL that does not start with a
	// scheme.
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		raw = strings.TrimLeft(raw, "/")
	}
	// Its client also reads "{...}" as a URI template with no variables.
	raw = templateExpression.ReplaceAllString(raw, "")
	t, err := parseTarget(raw)
	if err != nil {
		return nil, err
	}
	// Cookies last as long as one request and its redirects.
	var jar cookieJar
	for redirects := 0; ; redirects++ {
		res, location, err := c.hop(ctx, r, t, &jar)
		if err != nil {
			return nil, err
		}
		if location == nil {
			return res, nil
		}
		if redirects == maxRedirects {
			return nil, ErrTooManyRedirects
		}
		ref, err := parseTarget(*location)
		if err != nil {
			return nil, err
		}
		t = resolveTarget(t, ref)
		if t.scheme != "http" && t.scheme != "https" {
			return nil, ErrRedirectScheme
		}
	}
}

// hop sends one request. location is set when the response is a redirect to
// follow.
func (c *Client) hop(ctx context.Context, r Request, t target, jar *cookieJar) (*Response, *string, error) {
	if (t.scheme != "http" && t.scheme != "https") || t.host == "" {
		return nil, nil, HostError{}
	}
	// curl refuses a NUL in a name or password.
	if strings.Contains(t.userinfo, "%00") {
		return nil, nil, ErrBadURL
	}
	addrs, err := c.lookup(ctx, t.host, r.Timeout)
	if err != nil {
		return nil, nil, err
	}
	// Brackets hold an IPv6 address and nothing else.
	if strings.HasPrefix(t.host, "[") {
		a, err := netip.ParseAddr(strings.Trim(t.host, "[]"))
		if err != nil || !a.Is6() {
			return nil, nil, ErrBadURL
		}
	}
	u, err := t.request()
	if err != nil {
		return nil, nil, err
	}
	port := uint16(80)
	if t.scheme == "https" {
		port = 443
	}
	if t.port >= 0 {
		port = uint16(t.port)
	}

	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	var connectDeadline time.Time
	if r.ConnectTimeout > 0 {
		connect, cancel := context.WithTimeout(ctx, r.ConnectTimeout)
		defer cancel()
		connectDeadline, _ = connect.Deadline()
	}
	transport := c.transport(ctx, t.host, addrs, port, connectDeadline)
	defer transport.CloseIdleConnections()

	req := (&http.Request{Method: r.Method, URL: u, Host: u.Host, Header: header(r, t)}).WithContext(ctx)
	if cookies := jar.header(t); cookies != "" {
		req.Header.Set("Cookie", cookies)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 600 || !usableStatusLine(resp) {
		return nil, nil, fmt.Errorf("%w: %q", ErrStatus, shortened(resp.Proto+" "+resp.Status))
	}
	if !usableHeader(resp.Header) {
		return nil, nil, fmt.Errorf("%w: unusable response header", ErrStatus)
	}
	codings, err := encodings(resp.Header)
	if err != nil {
		return nil, nil, err
	}
	// curl skips an empty Location; PHP's client then joins every one.
	locations := resp.Header.Values("Location")
	first := ""
	for _, l := range locations {
		if first == "" {
			first = l
		} else if l != "" && l != first {
			return nil, nil, fmt.Errorf("%w: multiple Location headers", ErrBadURL)
		}
	}
	redirect := resp.StatusCode/100 == 3 && len(locations) > 0

	out := &Response{Status: resp.StatusCode}
	if r.StatusOnly && !redirect {
		return out, nil, nil
	}
	limit := r.MaxBody
	if limit <= 0 {
		limit = MaxBodyBytes
	}
	// As curl does, the body is read before anyone looks at the status: a
	// broken one fails a redirect and a 404 too.
	if r.Method == http.MethodHead {
		out.Body = []byte{}
	} else if out.Body, err = readBody(ctx, resp.Body, codings, limit); err != nil {
		return nil, nil, err
	}
	jar.extract(t, resp.Header.Values("Set-Cookie"))
	if !redirect {
		return out, nil, nil
	}
	location := strings.Join(locations, ", ")
	return out, &location, nil
}

// maxHeaderLine and maxHeaders are libcurl's limits.
const (
	maxHeaderLine = 100 << 10
	maxHeaders    = 5000
)

// usableStatusLine refuses what curl refuses and net/http lets through.
func usableStatusLine(resp *http.Response) bool {
	return resp.ProtoMajor > 0 && (resp.ProtoMajor > 1 || resp.ProtoMinor <= 1) &&
		len(resp.Status) <= maxHeaderLine && !strings.ContainsAny(resp.Status, "\x00\r")
}

// shortened keeps a server's words from filling a log line.
func shortened(s string) string {
	return s[:min(len(s), 200)]
}

// usableHeader refuses what PHP refuses and net/http lets through: a name that
// is not a token, a line over libcurl's 100 KiB and more than its 5000.
func usableHeader(h http.Header) bool {
	count := 0
	for name, values := range h {
		if count += len(values); count > maxHeaders {
			return false
		}
		for _, c := range []byte(strings.TrimRight(name, " \t")) {
			if !isAlnum(c) && strings.IndexByte("!#$%&'*+-.^_`|~", c) < 0 {
				return false
			}
		}
		for _, value := range values {
			if len(name)+len(value) > maxHeaderLine {
				return false
			}
		}
	}
	return true
}

// lookup resolves a hop's host. As in PHP, whose lookup ends before curl's
// clock starts, its time does not count against the request's; it has the same
// limit of its own, where PHP has only the system resolver's. A lookup that
// takes longer is one that failed.
func (c *Client) lookup(ctx context.Context, host string, timeout time.Duration) ([]netip.Addr, error) {
	lookupCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		lookupCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	addrs, err := c.resolveHost(lookupCtx, host)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, HostError{Host: host}
	}
	return addrs, err
}

func header(r Request, t target) http.Header {
	h := http.Header{"User-Agent": {r.UserAgent}}
	if r.Range != "" {
		h.Set("Range", r.Range)
	}
	if t.userinfo != "" {
		user, password, _ := strings.Cut(t.userinfo, ":")
		req := http.Request{Header: h}
		req.SetBasicAuth(unescape(user), unescape(password))
	}
	return h
}

// unescape decodes the escapes of userinfo, which parseTarget left well formed.
func unescape(s string) string {
	out, err := url.PathUnescape(s)
	if err != nil {
		return s
	}
	return out
}

// transport is for one hop to host, whose checked addresses are addrs: it
// connects to those and nothing else, uses no proxy and speaks HTTP/1.
// hopCtx bounds the hop; connectDeadline, when not zero, its connection.
func (c *Client) transport(hopCtx context.Context, host string, addrs []netip.Addr, port uint16, connectDeadline time.Time) *http.Transport {
	dial := func(ctx context.Context) (net.Conn, context.Context, context.CancelFunc, error) {
		var cancel context.CancelFunc
		if connectDeadline.IsZero() {
			ctx, cancel = context.WithCancel(ctx)
		} else {
			ctx, cancel = context.WithDeadline(ctx, connectDeadline)
		}
		// net/http may let a dial outlive its request.
		stop := context.AfterFunc(hopCtx, cancel)
		done := func() { stop(); cancel() }
		conn, err := c.DialAddrs(ctx, addrs, port)
		return conn, ctx, done, err
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	return &http.Transport{
		// No connection is kept for reuse, or net/http reads on and prints
		// what a server sends unasked to stderr. Unlike DisableKeepAlives
		// this adds no Connection header.
		MaxIdleConnsPerHost:    -1,
		DisableCompression:     true,
		Protocols:              protocols,
		MaxResponseHeaderBytes: 300 << 10,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, _, done, err := dial(ctx)
			done()
			return conn, err
		},
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			conn, ctx, done, err := dial(ctx)
			defer done()
			if err != nil {
				return nil, err
			}
			secured := tls.Client(conn, c.tlsConfig(host))
			if err := secured.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return secured, nil
		},
	}
}

// tlsConfig is Go's defaults and the RSA key exchange suites old servers need,
// which OpenSSL still offers.
func (c *Client) tlsConfig(host string) *tls.Config {
	var suites []uint16
	for _, s := range tls.CipherSuites() {
		suites = append(suites, s.ID)
	}
	suites = append(suites, tls.TLS_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_RSA_WITH_AES_128_CBC_SHA, tls.TLS_RSA_WITH_AES_256_CBC_SHA)
	return &tls.Config{
		ServerName:   strings.TrimRight(strings.Trim(host, "[]"), "."),
		RootCAs:      c.roots,
		MinVersion:   tls.VersionTLS12,
		CipherSuites: suites,
	}
}
