package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"
)

// DialFunc opens a connection, as net.Dialer.DialContext does.
type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// control refuses a socket to an address that is not public, whatever asked
// for it.
func control(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublic(ap.Addr()) {
		return fmt.Errorf("netguard: refusing to connect to %s", address)
	}
	return nil
}

func defaultDial() DialFunc {
	return (&net.Dialer{Control: control}).DialContext
}

// DialAddrs connects to the first of addrs that answers, each a public address.
// It dials addresses, never names, taking IPv4 and IPv6 in turn.
func (c *Client) DialAddrs(ctx context.Context, addrs []netip.Addr, port uint16) (net.Conn, error) {
	if len(addrs) == 0 {
		return nil, errors.New("netguard: no address to connect to")
	}
	for _, a := range addrs {
		if !IsPublic(a) {
			return nil, fmt.Errorf("netguard: refusing to connect to %s", a)
		}
	}
	addrs = alternateFamilies(addrs)
	var first error
	for i, a := range addrs {
		conn, err := c.dialOne(ctx, netip.AddrPortFrom(a, port).String(), len(addrs)-i)
		if err == nil {
			return conn, nil
		}
		if first == nil {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}

// alternateFamilies reorders addrs so that a family that cannot be reached
// (black-holed IPv6) does not use up the time before the other is tried.
func alternateFamilies(addrs []netip.Addr) []netip.Addr {
	var first, other []netip.Addr
	for _, a := range addrs {
		if a.Is4() == addrs[0].Is4() {
			first = append(first, a)
		} else {
			other = append(other, a)
		}
	}
	out := make([]netip.Addr, 0, len(addrs))
	for i := range max(len(first), len(other)) {
		if i < len(first) {
			out = append(out, first[i])
		}
		if i < len(other) {
			out = append(out, other[i])
		}
	}
	return out
}

// dialOne gives each address its share of the time left, at least 2 seconds,
// so one that never answers cannot use it all (curl tries them side by side).
func (c *Client) dialOne(ctx context.Context, address string, left int) (net.Conn, error) {
	if deadline, ok := ctx.Deadline(); ok && left > 1 {
		remaining := time.Until(deadline)
		share := max(remaining/time.Duration(left), min(2*time.Second, remaining))
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, share)
		defer cancel()
	}
	return c.dial(ctx, "tcp", address)
}
