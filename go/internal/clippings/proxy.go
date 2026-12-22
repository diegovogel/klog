package clippings

// A forward proxy that only reaches public addresses, for the browser that
// screenshots clippings (ScreenshotProxy and screenshot-proxy.cjs). The
// browser is started with --proxy-server pointing here and
// --proxy-bypass-list=<-loopback>, so every request it makes, including
// redirects, meta refreshes, script navigation and subresources, comes
// through here. Each host is resolved here and the connection goes to an
// address that was checked, so a DNS answer that changes in between cannot
// lead inside.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// proxyIdle is how long a server may send nothing, and how long connecting
// may take.
const proxyIdle = 30 * time.Second

// A page can make the browser send refused requests for as long as the capture
// runs, so only the first maxRefusals of each kind are kept, and only the start
// of a host longer than any real one.
const (
	maxRefusals    = 100
	maxRefusedHost = 300
)

// dialer is the part of netguard.Client the proxy reaches the network with.
type dialer interface {
	// Resolve returns host's addresses, all public, or an error.
	Resolve(ctx context.Context, host string) ([]netip.Addr, error)
	DialAddrs(ctx context.Context, addrs []netip.Addr, port uint16) (net.Conn, error)
}

// refusal is one request the proxy refused.
type refusal struct {
	Host string // as the request named it
	// Document is a plain-http request for a page or frame (the browser asks
	// for text/html only then). A tunnel says nothing of what it carries.
	Document bool
}

// captureProxy serves one capture.
type captureProxy struct {
	net      dialer
	listener net.Listener
	server   *http.Server
	served   chan struct{}

	ctx    context.Context // ends with Close
	cancel context.CancelFunc
	wg     sync.WaitGroup // the handlers
	idle   time.Duration  // proxyIdle; tests shorten it

	mu       sync.Mutex
	closed   bool
	conns    map[net.Conn]bool // tunnels, both ends
	refusals []refusal
	kept     map[bool]int // refusals by Document
}

// startProxy listens on a loopback port. Close it when the capture is over.
func startProxy(n dialer) (*captureProxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("starting the screenshot proxy: %w", err)
	}
	p := &captureProxy{net: n, listener: listener, served: make(chan struct{}), conns: map[net.Conn]bool{}, kept: map[bool]int{}, idle: proxyIdle}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.server = &http.Server{
		Handler:                      p,
		ReadHeaderTimeout:            proxyIdle,
		DisableGeneralOptionsHandler: true,
		// What a browser gets wrong is the page's doing, not the server's.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go func() {
		defer close(p.served)
		// It closes the listener however it returns, so after a failure the
		// browser cannot connect, which fails the capture.
		_ = p.server.Serve(listener)
	}()
	return p, nil
}

// URL is the proxy's host:port.
func (p *captureProxy) URL() string { return p.listener.Addr().String() }

// Refusals are the first requests refused, in order: maxRefusals documents and
// as many others.
func (p *captureProxy) Refusals() []refusal {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.refusals)
}

// Close stops the proxy and everything it has open.
func (p *captureProxy) Close() {
	p.mu.Lock()
	p.closed = true
	for c := range p.conns {
		_ = c.Close()
	}
	p.mu.Unlock()
	p.cancel()
	_ = p.server.Close()
	<-p.served
	p.wg.Wait()
}

func (p *captureProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		panic(http.ErrAbortHandler)
	}
	p.wg.Add(1)
	p.mu.Unlock()
	defer p.wg.Done()

	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	p.forward(w, r)
}

func (p *captureProxy) refuse(host string, document bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Counted apart, so that refused images cannot crowd out a refused page.
	if p.kept[document] == maxRefusals {
		return
	}
	p.kept[document]++
	if len(host) > maxRefusedHost {
		host = strings.Clone(host[:maxRefusedHost])
	}
	p.refusals = append(p.refusals, refusal{Host: host, Document: document})
}

// track has Close close c; false when the proxy is closed, and c with it.
func (p *captureProxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = c.Close()
		return false
	}
	p.conns[c] = true
	return true
}

func (p *captureProxy) drop(c net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.conns, c)
	_ = c.Close()
}

// dial connects to one of addrs, giving up after proxyIdle or with Close.
func (p *captureProxy) dial(addrs []netip.Addr, port uint16) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(p.ctx, p.idle)
	defer cancel()
	return p.net.DialAddrs(ctx, addrs, port)
}

// forward answers a plain-http request.
func (p *captureProxy) forward(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() || r.URL.Host == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	port := uint16(80)
	if s := r.URL.Port(); s != "" {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		port = uint16(n)
	}
	// As the browser library names it: lower case, no default port.
	host := strings.ToLower(r.URL.Host)
	if r.URL.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	} else {
		host = strings.TrimSuffix(host, ":80")
	}

	var addrs []netip.Addr
	err := errors.New("only http is forwarded")
	if r.URL.Scheme == "http" {
		addrs, err = p.net.Resolve(p.ctx, r.URL.Hostname())
	}
	if err != nil {
		p.refuse(host, strings.HasPrefix(r.Header.Get("Accept"), "text/html"))
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "Refused: not a public address")
		return
	}

	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	idle := time.AfterFunc(p.idle, cancel)
	defer idle.Stop()

	out := r.Clone(ctx)
	out.RequestURI = ""
	out.Host = r.URL.Host
	out.Close = false
	out.Header.Del("Connection")
	// The transport would add its own.
	if _, ok := out.Header["User-Agent"]; !ok {
		out.Header.Set("User-Agent", "")
	}
	if r.ContentLength == 0 {
		out.Body = nil
	} else {
		out.Body = io.NopCloser(&busy{r.Body, idle, p.idle})
	}
	transport := &http.Transport{
		DisableCompression: true,
		DisableKeepAlives:  true,
		// The addresses checked above, whatever name is asked for here.
		DialContext: func(context.Context, string, string) (net.Conn, error) { return p.dial(addrs, port) },
	}
	res, err := transport.RoundTrip(out)
	if err != nil || res.StatusCode < 200 {
		if err == nil {
			_ = res.Body.Close()
		}
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer res.Body.Close()

	header := w.Header()
	for name, values := range res.Header {
		header[name] = values
	}
	// The server would guess a type and add a date of its own.
	for _, name := range []string{"Content-Type", "Date"} {
		if _, ok := res.Header[name]; !ok {
			header[name] = nil
		}
	}
	w.WriteHeader(res.StatusCode)
	flusher := http.NewResponseController(w)
	_ = flusher.Flush()
	if _, err := io.Copy(&flushed{w, flusher}, &busy{res.Body, idle, p.idle}); err != nil {
		// The browser must not take a part for the whole.
		panic(http.ErrAbortHandler)
	}
}

// busy puts off the idle timer for as long as its reader delivers.
type busy struct {
	r    io.Reader
	idle *time.Timer
	d    time.Duration
}

func (b *busy) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.idle.Reset(b.d)
	return n, err
}

// flushed sends each write on at once: a page may wait on the start of a
// response that never ends.
type flushed struct {
	w io.Writer
	f *http.ResponseController
}

func (f *flushed) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.f.Flush()
	}
	return n, err
}

// tunnel answers CONNECT, which the browser uses for https and WebSockets.
func (p *captureProxy) tunnel(w http.ResponseWriter, r *http.Request) {
	var addrs []netip.Addr
	var port uint64
	err := errors.New("no port")
	if i := strings.LastIndexByte(r.RequestURI, ':'); i > 0 {
		if port, err = strconv.ParseUint(r.RequestURI[i+1:], 10, 16); err == nil && port > 0 {
			addrs, err = p.net.Resolve(p.ctx, r.RequestURI[:i])
		} else {
			err = errors.New("no port")
		}
	}

	conn, buffered, hijackErr := http.NewResponseController(w).Hijack()
	if hijackErr != nil {
		panic(http.ErrAbortHandler)
	}
	if !p.track(conn) {
		return
	}
	defer p.drop(conn)
	if err != nil {
		// The browser's own calls are not the page's doing. They are https: a
		// plain request for that name is a page's, and is reported.
		if r.RequestURI != accountsSink+":443" {
			p.refuse(r.RequestURI, false)
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\n\r\n")
		return
	}
	upstream, err := p.dial(addrs, uint16(port))
	if err != nil || !p.track(upstream) {
		return
	}
	defer p.drop(upstream)
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		// What the browser sent with its request is still in the buffer.
		early, _ := buffered.Reader.Peek(buffered.Reader.Buffered())
		if _, err := upstream.Write(early); err == nil {
			if _, err := io.Copy(upstream, conn); err == nil {
				closeWrite(upstream)
				return
			}
		}
		_ = upstream.Close()
	}()
	if _, err := io.Copy(conn, upstream); err != nil {
		_ = conn.Close()
	} else {
		closeWrite(conn)
	}
	<-done
}

// closeWrite ends one direction of a tunnel, leaving the other.
func closeWrite(c net.Conn) {
	if half, ok := c.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = c.Close()
}
