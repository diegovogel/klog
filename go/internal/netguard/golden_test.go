package netguard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// gstr is a golden string (go/tools/golden/php/lib.php): a JSON string, or
// {"b64": ...} for bytes that are not UTF-8. None here is long enough to be
// deflated.
type gstr string

func (g *gstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(g))
	}
	var o struct{ B64 string }
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(o.B64)
	*g = gstr(raw)
	return err
}

func golden(t *testing.T, name string, into any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &struct{ Data any }{Data: into}); err != nil {
		t.Fatal(err)
	}
}

func TestPolicy_Golden(t *testing.T) {
	var g struct {
		Subnets []string
		Answers []struct {
			Address string
			Public  bool
		}
		Literals []struct {
			Host   string
			Result []string
		}
	}
	golden(t, "hostvalidator_ips.json", &g)
	if len(g.Subnets) == 0 || len(g.Answers) == 0 || len(g.Literals) == 0 {
		t.Fatal("empty golden")
	}

	if len(g.Subnets) != len(nonPublic) {
		t.Fatalf("PHP refuses %d subnets, Go %d", len(g.Subnets), len(nonPublic))
	}
	for i, s := range g.Subnets {
		if want := netip.MustParsePrefix(s); nonPublic[i] != want {
			t.Errorf("subnet %d = %s, PHP has %s", i, nonPublic[i], want)
		}
	}
	for _, a := range g.Answers {
		if got := IsPublic(netip.MustParseAddr(a.Address)); got != a.Public {
			t.Errorf("IsPublic(%s) = %v, PHP says %v", a.Address, got, a.Public)
		}
	}
	for _, l := range g.Literals {
		res := &fakeResolver{}
		addrs, err := ResolvePublic(context.Background(), res, l.Host)
		if res.lookups() != 0 {
			t.Errorf("%q was looked up", l.Host)
		}
		switch {
		case l.Result == nil:
			if !errors.Is(err, ErrNotPublic) {
				t.Errorf("ResolvePublic(%q) = %v, %v; PHP refuses it", l.Host, addrs, err)
			}
		case err != nil || len(addrs) != 1 || addrs[0] != netip.MustParseAddr(l.Result[0]):
			t.Errorf("ResolvePublic(%q) = %v, %v; PHP gives %v", l.Host, addrs, err, l.Result)
		}
	}
}

type uriCase struct {
	URL      gstr
	Scheme   gstr
	Host     gstr
	Port     *int
	Userinfo gstr
	Error    string
}

func TestURL_Golden(t *testing.T) {
	var g struct {
		Urls []struct {
			In gstr
			uriCase
		}
		Redirects []struct {
			Base     string
			Location gstr
			URL      gstr
			Error    string
		}
	}
	golden(t, "url_check.json", &g)
	if len(g.Urls) == 0 || len(g.Redirects) == 0 {
		t.Fatal("empty golden")
	}

	for _, c := range g.Urls {
		got, err := parseTarget(string(c.In))
		if c.Error != "" {
			if !errors.Is(err, ErrBadURL) {
				t.Errorf("parseTarget(%q) = %q, %v; PHP refuses it", c.In, got, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseTarget(%q): %v; PHP reads %q", c.In, err, c.URL)
			continue
		}
		port := -1
		if c.Port != nil {
			port = *c.Port
		}
		if got.String() != string(c.URL) || got.scheme != string(c.Scheme) || got.host != string(c.Host) ||
			got.port != port || got.userinfo != string(c.Userinfo) {
			t.Errorf("parseTarget(%q) = %q (%+v); PHP reads %q, host %q, port %d, userinfo %q",
				c.In, got, got, c.URL, c.Host, port, c.Userinfo)
		}
	}

	for _, c := range g.Redirects {
		base, err := parseTarget(c.Base)
		if err != nil {
			t.Fatal(err)
		}
		var to target
		outcome := ""
		ref, err := parseTarget(string(c.Location))
		if err != nil {
			outcome = "malformed"
		} else {
			switch to = resolveTarget(base, ref); {
			case to.scheme != "http" && to.scheme != "https":
				outcome = "scheme"
			case to.host == "":
				outcome = "no_host"
			}
		}
		switch {
		case outcome != c.Error:
			t.Errorf("%s then %q: %q (%q), PHP: %q %q", c.Base, c.Location, outcome, to, c.Error, c.URL)
		case outcome == "" && to.String() != string(c.URL):
			t.Errorf("%s then %q = %q, PHP goes to %q", c.Base, c.Location, to, c.URL)
		}
	}
}
