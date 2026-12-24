package netguard

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// gstr is a golden string (go/tools/golden/php/lib.php): a JSON string, or
// an object holding its bytes where they are not UTF-8 ("b64") or are many
// ("deflate").
type gstr string

func (g *gstr) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(g))
	}
	var o struct{ B64, Deflate string }
	if err := json.Unmarshal(b, &o); err != nil {
		return err
	}
	raw, err := base64.StdEncoding.DecodeString(o.B64 + o.Deflate)
	if err == nil && o.Deflate != "" {
		raw, err = io.ReadAll(flate.NewReader(bytes.NewReader(raw)))
	}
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
		Parts []struct {
			In    gstr
			Parts *struct {
				Scheme, User, Pass, Host, Path, Query, Fragment *gstr
				Port                                            *int
			}
		}
		Redirects []struct {
			Base     string
			Location gstr
			URL      gstr
			Error    string
		}
	}
	golden(t, "url_check.json", &g)
	if len(g.Urls) == 0 || len(g.Parts) == 0 || len(g.Redirects) == 0 {
		t.Fatal("empty golden")
	}

	for _, c := range g.Parts {
		p, ok := parseURL(string(c.In))
		if ok != (c.Parts != nil) {
			t.Errorf("parseURL(%q) = %+v, %v; PHP's parse_url: %v", c.In, p, ok, c.Parts != nil)
			continue
		}
		if !ok {
			continue
		}
		want := urlParts{}
		for _, part := range []struct {
			php *gstr
			to  *string
			has *bool
		}{
			{c.Parts.Scheme, &want.scheme, &want.hasScheme}, {c.Parts.User, &want.user, &want.hasUser},
			{c.Parts.Pass, &want.pass, &want.hasPass}, {c.Parts.Host, &want.host, &want.hasHost},
			{c.Parts.Path, &want.path, &want.hasPath}, {c.Parts.Query, &want.query, &want.hasQuery},
			{c.Parts.Fragment, &want.fragment, &want.hasFragment},
		} {
			if part.php != nil {
				*part.to, *part.has = string(*part.php), true
			}
		}
		if c.Parts.Port != nil {
			want.port, want.hasPort = *c.Parts.Port, true
		}
		if p != want {
			t.Errorf("parseURL(%q) = %+v, PHP's parse_url %+v", c.In, p, want)
		}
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

type urlCase struct {
	URL   gstr
	Valid bool
}

// phpURLs are the strings of php_url.json with filter_var's answer.
func phpURLs(t *testing.T) []urlCase {
	t.Helper()
	var g struct{ Cases []urlCase }
	golden(t, "php_url.json", &g)
	if len(g.Cases) < 1000 {
		t.Fatalf("%d cases", len(g.Cases))
	}
	return g.Cases
}

func TestValidURL_AsPHP(t *testing.T) {
	valid, failed := 0, 0
	for _, c := range phpURLs(t) {
		if c.Valid {
			valid++
		}
		if got := ValidURL(string(c.URL)); got != c.Valid {
			t.Errorf("ValidURL(%q) = %v, PHP says %v", c.URL, got, c.Valid)
			if failed++; failed == 30 {
				t.Fatal("too many differences")
			}
		}
	}
	// Both answers are well represented, so neither passes by default.
	if valid < 200 {
		t.Errorf("only %d valid cases", valid)
	}
}

func FuzzValidURL(f *testing.F) {
	for _, s := range []string{"http://a-./", "http://u@[::1]:80/x?y#z", "file:///x", "http://[", "a:1", ":1",
		// The bytes the property is about.
		"http://a b/", " http://h/", "http://h/\t", "http://h/\x00", "http://h/\x7f", "http://é.invalid/", "http://h/\xff",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if ValidURL(s) && strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
			t.Errorf("ValidURL(%q): a byte PHP's filter strips", s)
		}
	})
}
