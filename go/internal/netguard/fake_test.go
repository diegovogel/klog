package netguard

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeResolver answers from hosts, and knows no other name.
type fakeResolver struct {
	hosts map[string][]string
	// four is what a lookup of IPv4 alone answers, where it differs.
	four map[string][]string

	mu    sync.Mutex
	asked []string
}

func (f *fakeResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, host)
	addrs, ok := f.hosts[host]
	switch network {
	case "ip":
	case "ip4":
		if four, set := f.four[host]; set {
			addrs = four
		}
	default:
		return nil, errors.New("want both families, or IPv4")
	}
	if !ok {
		return nil, errors.New("no such host")
	}
	var out []netip.Addr
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, nil
}

func (f *fakeResolver) lookups() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

// wire is the network of a test: a server on loopback that every dialed
// address reaches, and the resolver in front of it.
type wire struct {
	t        *testing.T
	listener net.Listener
	resolver *fakeResolver
	down     map[string]bool
	// respond returns the bytes to answer a request head with.
	respond func(head []string) string

	mu     sync.Mutex
	heads  [][]string
	dialed []string
}

const public1, public2 = "93.184.215.14", "93.184.215.15"

// newWire starts a server where pub.invalid and other.invalid are public.
func newWire(t *testing.T, respond func(head []string) string) *wire {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w := &wire{t: t, listener: l, respond: respond, down: map[string]bool{}, resolver: &fakeResolver{hosts: map[string][]string{
		"pub.invalid": {public1}, "other.invalid": {public2}, "priv.invalid": {"10.0.0.1"},
	}}}
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			serving.Go(func() { w.serve(c) })
		}
	})
	t.Cleanup(func() {
		_ = l.Close()
		serving.Wait()
	})
	return w
}

func (w *wire) serve(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(c)
	var head []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		if line = strings.TrimRight(line, "\r\n"); line == "" {
			break
		}
		head = append(head, line)
	}
	w.mu.Lock()
	w.heads = append(w.heads, head)
	w.mu.Unlock()
	out := w.respond(head)
	// A HEAD response has no body, unless the case is a server that sends one.
	if sendsOne := strings.HasSuffix(out, stray); sendsOne {
		out = strings.TrimSuffix(out, stray)
	} else if strings.HasPrefix(head[0], "HEAD ") {
		if i := strings.Index(out, "\r\n\r\n"); i >= 0 {
			out = out[:i+4]
		}
	}
	if answer, held, ok := strings.Cut(out, hold); ok {
		_, _ = c.Write([]byte(answer + held))
		// Keep the connection open until the client closes it.
		_, _ = r.ReadByte()
		return
	}
	_, _ = c.Write([]byte(out))
}

// hold in an answer keeps the connection open after it; stray at its end
// sends a HEAD its body too.
const (
	hold  = "\x00hold"
	stray = "\x00stray"
)

func (w *wire) dial(ctx context.Context, network, address string) (net.Conn, error) {
	w.mu.Lock()
	w.dialed = append(w.dialed, address)
	down := w.down[address]
	w.mu.Unlock()
	if down {
		return nil, errors.New("connection refused")
	}
	return (&net.Dialer{}).DialContext(ctx, network, w.listener.Addr().String())
}

func (w *wire) client() *Client {
	return NewClient(Config{Resolver: w.resolver, Dial: w.dial})
}

// requests are the request lines, each with its Host.
func (w *wire) requests() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, h := range w.heads {
		line := strings.TrimSuffix(h[0], " HTTP/1.1")
		for _, field := range h[1:] {
			if host, ok := strings.CutPrefix(field, "Host: "); ok {
				line += " @" + host
			}
		}
		out = append(out, line)
	}
	return out
}

func (w *wire) dials() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.dialed)
}

func answer(status string, body string, fields ...string) string {
	head := "HTTP/1.1 " + status + "\r\n"
	for _, f := range fields {
		head += f + "\r\n"
	}
	return head + "Content-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
}

// pages answers by request target.
func pages(m map[string]string) func([]string) string {
	return func(head []string) string {
		target := strings.Split(head[0], " ")[1]
		if out, ok := m[target]; ok {
			return out
		}
		return answer("200 OK", "path "+target)
	}
}

func get(c *Client, url string) (*Response, error) {
	return c.Do(context.Background(), Request{Method: "GET", URL: url, UserAgent: "test", Timeout: 5 * time.Second})
}
