// Package netguard is the only way out to an address a user supplied. Every
// connection goes to an address that was checked to be public, and everything
// that cannot be checked is refused.
package netguard

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
)

// Resolver is the part of net.Resolver netguard uses.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// nonPublic is HostValidator::NON_PUBLIC_SUBNETS, in its order.
var nonPublic = prefixes(
	"127.0.0.0/8", "10.0.0.0/8", "192.168.0.0/16", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24",
	"172.16.0.0/12", "169.254.0.0/16", "198.18.0.0/15", "0.0.0.0/8", "240.0.0.0/4", "100.64.0.0/10",
	"::1/128", "fc00::/7", "fe80::/10", "fec0::/10", "::ffff:0:0/96", "::/128", "::/96", "2002::/16",
	"2001::/32", "2001:db8::/32", "2001:2::/48", "64:ff9b::/96", "64:ff9b:1::/48",
	"224.0.0.0/4", "ff00::/8", "100::/64", "::ffff:0:0:0/96", "192.0.0.0/24", "3fff::/20", "5f00::/16",
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, p := range list {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

// IsPublic reports whether a is an address on the public internet. An address
// with a zone never is: Prefix.Contains ignores zones.
func IsPublic(a netip.Addr) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// ErrNotPublic is PHP's NonPublicUrlException: a URL that is not http or https
// with a host that resolves to public addresses only.
var ErrNotPublic = errors.New("not a public host")

// HostError names the refused host. An empty Host is a URL that is not http or
// https or has no host.
type HostError struct {
	Host string
	// unpinnable is a host PHP cannot pin: curl reads a leading - or + as an
	// instruction about the pin.
	unpinnable bool
}

func (e HostError) Error() string {
	switch {
	case e.Host == "":
		return "Not an http(s) URL with a host"
	case e.unpinnable:
		return e.Host + " cannot be pinned"
	}
	return e.Host + " is not a public host"
}

// Is makes every HostError an ErrNotPublic.
func (e HostError) Is(target error) bool { return target == ErrNotPublic }

// ResolvePublic returns the addresses of host, all public, in the resolver's
// order. A host with one address that is not public is refused whole, as is one
// the resolver does not know. A canceled context is returned as it is.
func ResolvePublic(ctx context.Context, r Resolver, host string) ([]netip.Addr, error) {
	refused := HostError{Host: host}
	h := strings.Trim(host, "[]")
	if h == "" {
		return nil, refused
	}
	if a, err := netip.ParseAddr(h); err == nil && a.Zone() == "" {
		return public(refused, a)
	}
	// An IPv6 zone, a percent escape or a raw international name. PHP's
	// lookup fails for each.
	for i := range len(h) {
		if h[i] < 0x21 || h[i] > 0x7E || h[i] == ':' || h[i] == '%' {
			return nil, refused
		}
	}
	// The system resolver reads the old spellings of IPv4 as addresses
	// (8.1, 010.0.0.1), so they are read here the same way, without a lookup.
	if strings.Trim(h, "0123456789.") == "" && !strings.HasSuffix(h, ".") {
		a, ok := inetAton(h)
		if !ok {
			return nil, refused
		}
		return public(refused, a)
	}
	// Hex parts, and numbers with a trailing dot: a transport may connect to
	// the address while a lookup reads a name.
	if numericIPv4Shape(strings.TrimRight(h, ".")) {
		return nil, refused
	}
	addrs, err := r.LookupNetIP(ctx, "ip", h)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil || len(addrs) == 0 {
		return nil, refused
	}
	addrs = unmapIPv4(ctx, r, h, addrs)
	for _, a := range addrs {
		if !IsPublic(a) {
			return nil, refused
		}
	}
	return addrs, nil
}

// unmapIPv4 undoes what Go does to an IPv4 address of a hosts file, which it
// returns in the IPv6 form that is otherwise refused. Only an address that an
// IPv4 lookup also gives is undone: a mapped AAAA record stays refused.
func unmapIPv4(ctx context.Context, r Resolver, host string, addrs []netip.Addr) []netip.Addr {
	if !slices.ContainsFunc(addrs, netip.Addr.Is4In6) {
		return addrs
	}
	four, err := r.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return addrs
	}
	for i := range four {
		four[i] = four[i].Unmap()
	}
	out := slices.Clone(addrs)
	for i, a := range out {
		// The plain form beside the mapped one means two records, A and AAAA.
		if v4 := a.Unmap(); a.Is4In6() && slices.Contains(four, v4) && !slices.Contains(addrs, v4) {
			out[i] = v4
		}
	}
	return out
}

func public(refused HostError, a netip.Addr) ([]netip.Addr, error) {
	if !IsPublic(a) {
		return nil, refused
	}
	return []netip.Addr{a}, nil
}

// inetAton reads digits and dots as glibc's inet_aton does: one to four parts,
// decimal or octal with a leading 0, the last part filling the rest.
func inetAton(s string) (netip.Addr, bool) {
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	var value uint64
	for i, part := range parts {
		base := uint64(10)
		if len(part) > 1 && part[0] == '0' {
			base = 8
		}
		if part == "" {
			return netip.Addr{}, false
		}
		var n uint64
		for _, c := range []byte(part) {
			d := uint64(c - '0')
			if d >= base {
				return netip.Addr{}, false
			}
			if n = n*base + d; n > 0xFFFFFFFF {
				return netip.Addr{}, false
			}
		}
		if i == len(parts)-1 {
			if n >= 1<<(8*(4-i)) {
				return netip.Addr{}, false
			}
			value |= n
		} else {
			if n > 0xFF {
				return netip.Addr{}, false
			}
			value |= n << (24 - 8*i)
		}
	}
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)}), true
}

// numericIPv4Shape is Guzzle's HostValidator::isNumericIpv4Host.
func numericIPv4Shape(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		digits := "0123456789"
		switch {
		case part == "":
			return false
		case strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X"):
			part, digits = part[2:], "0123456789abcdefABCDEF"
			if part == "" {
				return false
			}
		case part[0] == '0':
			digits = "01234567"
		}
		if strings.Trim(part, digits) != "" {
			return false
		}
	}
	return true
}
