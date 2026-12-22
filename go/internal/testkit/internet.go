package testkit

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/diegovogel/klog/internal/netguard"
)

// Internet is the network a test app reaches instead of the real one. Every
// address netguard dials is one server in this process, whose handler tells
// the sites apart by the request's Host.
type Internet struct {
	address string

	mu     sync.Mutex
	hosts  map[string][]netip.Addr
	down   map[string]bool
	seen   []Seen
	dialed []string
}

// Seen is a request the fake internet got.
type Seen struct {
	Method, Host, URI string
	Header            http.Header
}

// NewInternet starts a fake internet that handler answers for, until the test
// ends. It knows no host name until Set gives it one.
func NewInternet(t testing.TB, handler http.Handler) *Internet {
	t.Helper()
	i := &Internet{hosts: map[string][]netip.Addr{}, down: map[string]bool{}}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i.mu.Lock()
		i.seen = append(i.seen, Seen{Method: r.Method, Host: r.Host, URI: r.RequestURI, Header: r.Header.Clone()})
		i.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	i.address = s.Listener.Addr().String()
	return i
}

// WithInternet gives the app i for a network.
func WithInternet(i *Internet) Option { return func(o *options) { o.internet = i } }

// Set is what looking host up answers. netguard checks the addresses, so
// they must be public ones for a request to be made.
func (i *Internet) Set(host string, addrs ...string) {
	var parsed []netip.Addr
	for _, a := range addrs {
		parsed = append(parsed, netip.MustParseAddr(a))
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.hosts[host] = parsed
}

// Down makes connecting to the address addr fail.
func (i *Internet) Down(addr string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.down[addr] = true
}

// Requests are the requests received, in order.
func (i *Internet) Requests() []Seen {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.seen)
}

// Dialed is every address netguard asked to connect to, as ip:port.
func (i *Internet) Dialed() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return slices.Clone(i.dialed)
}

// network is i's resolver and dialer, or those of no network for a nil i.
func (i *Internet) network() (netguard.Resolver, netguard.DialFunc) {
	if i == nil {
		return offline{}, func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("testkit: no network")
		}
	}
	return i, i.dial
}

type offline struct{}

func (offline) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errors.New("testkit: no network")
}

// LookupNetIP makes Internet the app's resolver.
func (i *Internet) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	addrs, ok := i.hosts[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return slices.Clone(addrs), nil
}

func (i *Internet) dial(ctx context.Context, network, address string) (net.Conn, error) {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return nil, err
	}
	i.mu.Lock()
	i.dialed = append(i.dialed, address)
	down := i.down[ap.Addr().String()]
	i.mu.Unlock()
	if down {
		return nil, errors.New("testkit: connection refused")
	}
	return (&net.Dialer{}).DialContext(ctx, network, i.address)
}
