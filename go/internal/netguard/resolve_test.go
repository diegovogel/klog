package netguard

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"testing"
)

// tests/Datasets/NonPublicHosts.php.
var nonPublicHosts = []struct{ name, host string }{
	{"loopback", "127.0.0.1"},
	{"localhost", "localhost"},
	{"private", "10.1.2.3"},
	{"link-local cloud metadata", "169.254.169.254"},
	{"shared address space, used by Tailscale", "100.64.0.1"},
	{"benchmarking", "198.18.0.1"},
	{"documentation", "192.0.2.10"},
	{"multicast", "224.0.0.1"},
	{"unspecified", "0.0.0.0"},
	{"IPv6 loopback", "[::1]"},
	{"IPv6 unique local", "[fd00::1]"},
	{"IPv4-mapped loopback", "[::ffff:127.0.0.1]"},
	{"IPv4-mapped loopback in hex", "[::ffff:7f00:1]"},
	{"IPv4-translated loopback", "[::ffff:0:7f00:1]"},
	{"NAT64 loopback", "[64:ff9b::7f00:1]"},
	{"6to4 loopback", "[2002:7f00:1::]"},
	{"IPv6 documentation", "[2001:db8::1]"},
	{"IPv6 discard", "[100::1]"},
	{"IPv6 multicast", "[ff02::1]"},
	{"IETF protocol assignments, used for cloud metadata", "192.0.0.192"},
	{"IPv6 documentation, the second prefix", "[3fff::1]"},
	{"IPv6 segment routing", "[5f00::1]"},
}

func TestHostValidator_ResolvePublic_RefusesAnAddressThatIsNotOnThePublicInternet(t *testing.T) {
	for _, tc := range nonPublicHosts {
		t.Run(tc.name, func(t *testing.T) {
			res := &fakeResolver{hosts: map[string][]string{"localhost": {"127.0.0.1", "::1"}}}
			addrs, err := ResolvePublic(context.Background(), res, tc.host)
			if addrs != nil || !errors.Is(err, ErrNotPublic) {
				t.Errorf("ResolvePublic(%q) = %v, %v; want ErrNotPublic", tc.host, addrs, err)
			}
		})
	}
}

func TestHostValidator_ResolvePublic_AllowsAPublicAddress(t *testing.T) {
	for _, tc := range []struct{ name, host, want string }{
		{"IPv4", "93.184.215.14", "93.184.215.14"},
		{"IPv6 in brackets", "[2606:4700:4700::1111]", "2606:4700:4700::1111"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addrs, err := ResolvePublic(context.Background(), &fakeResolver{}, tc.host)
			if err != nil || !slices.Equal(addrs, []netip.Addr{netip.MustParseAddr(tc.want)}) {
				t.Errorf("ResolvePublic(%q) = %v, %v; want %s", tc.host, addrs, err, tc.want)
			}
		})
	}
}

// The old spellings of IPv4. glibc 2.39 and 2.43 read each of these as PHP's
// production server does: digits and dots by inet_aton, hex and a trailing dot
// by asking DNS, which knows no such name.
func TestResolvePublic_NumericHosts(t *testing.T) {
	for host, want := range map[string]string{
		"2130706433":      "",
		"127.1":           "",
		"017700000001":    "",
		"0127.0.0.1":      "87.0.0.1",
		"1.1":             "1.0.0.1",
		"010.0.0.1":       "8.0.0.1",
		"8.0x1":           "",
		"16843009":        "1.1.1.1",
		"1.65793":         "1.1.1.1",
		"1.1.257":         "1.1.1.1",
		"4294967295":      "",
		"4294967296":      "",
		"1.16777216":      "",
		"1.1.65536":       "",
		"1.1.1.256":       "",
		"256.1.1.1":       "",
		"08":              "",
		"1.2.3.4.5":       "",
		"1..1":            "",
		".1":              "",
		"0x7f000001":      "",
		"0x01010101":      "",
		"0x1.1":           "",
		"127.0.0.1.":      "",
		"1.1.1.1.":        "",
		"1.1..":           "",
		"16843009.":       "",
		"1.0x1.":          "",
		"１２７.0.0.1":       "",
		"bücher.test":     "",
		"pub%2einvalid":   "",
		"fe80::1%lo0":     "",
		"[fe80::1%25en0]": "",
		"a b":             "",
		"a:80":            "",
		"":                "",
		"[]":              "",
	} {
		res := &fakeResolver{}
		addrs, err := ResolvePublic(context.Background(), res, host)
		switch {
		case res.lookups() != 0:
			t.Errorf("%q was looked up as %q", host, res.asked)
		case want == "" && !errors.Is(err, ErrNotPublic):
			t.Errorf("ResolvePublic(%q) = %v, %v; want it refused", host, addrs, err)
		case want != "" && (err != nil || len(addrs) != 1 || addrs[0].String() != want):
			t.Errorf("ResolvePublic(%q) = %v, %v; want %s", host, addrs, err, want)
		}
	}
}

func TestResolvePublic_Names(t *testing.T) {
	res := &fakeResolver{hosts: map[string][]string{
		"pub.invalid":   {public1, "2606:4700:4700::1111"},
		"mixed.invalid": {public1, "10.0.0.1"},
		"six.invalid":   {public1, "::1"},
		"empty.invalid": {},
		"xn--a.invalid": {public1},
		"a_b.invalid":   {public1},
		"a..b":          {public1},
		"0x.invalid":    {public1},
		"1.2.3.4.name.": {public1},
	}}
	for _, host := range []string{"pub.invalid", "xn--a.invalid", "a_b.invalid", "a..b", "0x.invalid", "1.2.3.4.name."} {
		if addrs, err := ResolvePublic(context.Background(), res, host); err != nil || len(addrs) == 0 {
			t.Errorf("ResolvePublic(%q) = %v, %v", host, addrs, err)
		}
	}
	addrs, _ := ResolvePublic(context.Background(), res, "pub.invalid")
	if len(addrs) != 2 || addrs[0].String() != public1 {
		t.Errorf("addresses = %v, want the resolver's, in its order", addrs)
	}
	for _, host := range []string{"mixed.invalid", "six.invalid", "empty.invalid", "unknown.invalid"} {
		addrs, err := ResolvePublic(context.Background(), res, host)
		var named HostError
		if addrs != nil || !errors.As(err, &named) || named.Host != host || err.Error() != host+" is not a public host" {
			t.Errorf("ResolvePublic(%q) = %v, %v; want it refused", host, addrs, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ResolvePublic(ctx, &fakeResolver{}, "pub.invalid"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotPublic) {
		t.Errorf("a canceled lookup = %v, want context.Canceled", err)
	}
}

// On Linux, Go returns an IPv4 address of a hosts file in its IPv6 form, which
// a lookup of IPv4 gives too. A mapped AAAA record stays refused.
func TestResolvePublic_HostsFile(t *testing.T) {
	const mapped = "::ffff:" + public1
	res := &fakeResolver{
		hosts: map[string][]string{
			"file.invalid":    {mapped},
			"private.invalid": {"::ffff:10.0.0.1"},
			"record.invalid":  {mapped},
			"both.invalid":    {public1, mapped},
		},
		four: map[string][]string{"record.invalid": {}},
	}
	addrs, err := ResolvePublic(context.Background(), res, "file.invalid")
	if err != nil || len(addrs) != 1 || addrs[0].String() != public1 {
		t.Errorf("a hosts file: %v, %v", addrs, err)
	}
	for _, host := range []string{"private.invalid", "record.invalid", "both.invalid"} {
		if addrs, err := ResolvePublic(context.Background(), res, host); !errors.Is(err, ErrNotPublic) {
			t.Errorf("%s: %v, %v; want it refused", host, addrs, err)
		}
	}
}

func TestIsPublic_Unusable(t *testing.T) {
	for _, a := range []netip.Addr{{}, netip.MustParseAddr("2606:4700:4700::1111").WithZone("eth0")} {
		if IsPublic(a) {
			t.Errorf("IsPublic(%v) = true", a)
		}
	}
}

func FuzzResolvePublic(f *testing.F) {
	for _, tc := range nonPublicHosts {
		f.Add(tc.host, "93.184.215.14")
	}
	f.Add("pub.invalid", "10.0.0.1")
	f.Add("pub.invalid", "::ffff:8.8.8.8")
	f.Add("127.1", "1.1.1.1")
	f.Add("93.184.215.14", "127.0.0.1")
	f.Fuzz(func(t *testing.T, host, answer string) {
		a, err := netip.ParseAddr(answer)
		if err != nil {
			return
		}
		res := &answering{a}
		addrs, err := ResolvePublic(context.Background(), res, host)
		if err != nil {
			if addrs != nil {
				t.Fatalf("%q: addresses %v with error %v", host, addrs, err)
			}
			return
		}
		if len(addrs) == 0 {
			t.Fatalf("%q: no address and no error", host)
		}
		for _, got := range addrs {
			if !IsPublic(got) {
				t.Fatalf("%q: %v is not public", host, got)
			}
		}
	})
}

// answering knows every name, as one address.
type answering struct{ addr netip.Addr }

func (a *answering) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{a.addr}, nil
}
