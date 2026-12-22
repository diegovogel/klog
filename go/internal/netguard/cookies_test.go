package netguard

import (
	"strconv"
	"strings"
	"testing"
)

// Each case is what PHP's client sent after a redirect with the same
// Set-Cookie fields.
func TestCookies_AsPHPsClient(t *testing.T) {
	const from, to = "http://site.invalid/news/article", "http://site.invalid/session/check"
	var many, kept []string
	for i := range 60 {
		many = append(many, "c"+strconv.Itoa(i)+"=1")
	}
	for i := range 50 {
		kept = append(kept, "c"+strconv.Itoa(i)+"=1")
	}
	for _, tc := range []struct {
		from, to string
		set      []string
		want     string
	}{
		// No Path means "/", not the directory of the request.
		{set: []string{"sid=1"}, want: "sid=1"},
		{set: []string{"sid=1; HttpOnly; SameSite=Lax"}, want: "sid=1"},
		{set: []string{"  sid = 1 ;  Path = / "}, want: "sid=1"},
		{set: []string{"sid=1; Name=x; Value=y; HostOnly"}, want: "sid=1"},
		{set: []string{"sid=1; Path=/"}, want: "sid=1"},
		{set: []string{"sid=1; Path=/session"}, want: "sid=1"},
		{set: []string{"sid=1; Path=/other"}},
		{set: []string{"sid=1; Path=rel"}},
		{set: []string{"sid=1; Path="}},

		{set: []string{"sid=1; Max-Age=60"}, want: "sid=1"},
		{set: []string{"sid=1; Max-Age=0"}},
		{set: []string{"sid=1; Expires=Wed, 21 Oct 2099 07:28:00 GMT"}, want: "sid=1"},
		{set: []string{"sid=1; Expires=Thu, 01 Jan 1970 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=Thu, 01-Jan-1970 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=whenever"}, want: "sid=1"},
		{set: []string{"sid=1; Expires=Thu, 01 Foo 2015 00:00:01 GMT"}, want: "sid=1"},
		{set: []string{"sid=1; Expires=Thu, 32 Jan 2015 00:00:01 GMT"}, want: "sid=1"},
		// Every other way of writing a past date that strtotime reads.
		{set: []string{"sid=1; Expires=Thu, 1-Jan-1970 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=thu, 01 jan 1970 00:00:01 gmt"}},
		{set: []string{"sid=1; Expires=Thu, 01 Jan 1970 00:00:01"}},
		{set: []string{"sid=1; Expires=01 Jan 1970 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=Thu, 01 January 1970 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=Thu,01 Jan 1970 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=Wed, 21 Oct 2015 07:28:00 GMT+00:00"}},
		{set: []string{"sid=1; Expires=Thu, 01 Sept 2015 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=Thursday, 01-Jan-70 00:00:01 GMT"}},
		{set: []string{"sid=1; Expires=Thu Jan  1 00:00:01 1970"}},
		{set: []string{"sid=1; Expires=2001-01-01"}},
		{set: []string{"sid=1; Expires=2001-01-01T10:00:00Z"}},
		{set: []string{"sid=1; Expires=Thu, 01 Jan 2099 00:00:01"}, want: "sid=1"},
		{set: []string{"sid=1; Expires=01 January 2099"}, want: "sid=1"},
		// An Expires of 0 counts as none, so Max-Age decides.
		{set: []string{"sid=1; Max-Age=60; Expires=Thu, 01 Jan 1970 00:00:00 GMT"}, want: "sid=1"},
		{set: []string{"sid=1; Max-Age=60; Expires=Thu, 01 Jan 1970 00:00:01 GMT"}},

		{set: []string{"sid=1; Domain=site.invalid"}, want: "sid=1"},
		{set: []string{"sid=1; Domain=.site.invalid"}, want: "sid=1"},
		{set: []string{"sid=1; Domain=invalid"}, want: "sid=1"},
		{set: []string{"sid=1; Domain=other.invalid."}, want: "sid=1"},
		{set: []string{"sid=1; Domain="}, want: "sid=1"},
		{set: []string{"sid=1; Domain=other.invalid"}},
		{set: []string{"sid=1; Domain=."}},
		{to: "http://sub.site.invalid/x", set: []string{"sid=1"}},
		{to: "http://sub.site.invalid/x", set: []string{"sid=1; Domain=site.invalid"}, want: "sid=1"},
		{from: "http://93.184.215.14/a", to: "http://93.184.215.14/b", set: []string{"sid=1; Domain=93.184.215.14"}, want: "sid=1"},
		{from: "http://a.93.184.215.14/", to: "http://b.93.184.215.14/", set: []string{"sid=1; Domain=93.184.215.14"}},

		{set: []string{"sid=1; Secure"}},
		{to: "https://site.invalid/", set: []string{"sid=1; Secure"}, want: "sid=1"},

		// Values go back as they came.
		{set: []string{"sid="}, want: "sid="},
		{set: []string{"sid=a,b c"}, want: "sid=a,b c"},
		{set: []string{`sid="q v"`}, want: `sid="q v"`},
		{set: []string{"sid=a=b"}, want: "sid=a=b"},
		{set: []string{"sid=café"}, want: "sid=café"},
		{set: []string{"a[0]=1"}, want: "a[0]=1"},
		{set: []string{"sid"}},
		{set: []string{"=v"}},
		{set: []string{"a{=1"}},
		{set: []string{"a b=1", "c=2"}, want: "c=2"},
		{set: []string{"sid=" + strings.Repeat("a", 9000), "t=1"}, want: "t=1"},

		{set: []string{"b=2", "a=1"}, want: "b=2; a=1"},
		{set: []string{"a=1", "b=2", "a=3"}, want: "b=2; a=3"},
		{set: []string{"a=1", "b=2", "a=1"}, want: "a=1; b=2"},
		{set: []string{"a=1", "a=; Max-Age=0"}},
		{set: many, want: strings.Join(kept, "; ")},
	} {
		if tc.from == "" {
			tc.from = from
		}
		if tc.to == "" {
			tc.to = to
		}
		first, err := parseTarget(tc.from)
		if err != nil {
			t.Fatal(err)
		}
		next, err := parseTarget(tc.to)
		if err != nil {
			t.Fatal(err)
		}
		var jar cookieJar
		jar.extract(first, tc.set)
		if got := jar.header(next); got != tc.want {
			t.Errorf("%.80q from %s to %s: sent %.80q, want %.80q", tc.set, tc.from, tc.to, got, tc.want)
		}
	}
}

// Each time is PHP's strtotime of the same value.
func TestCookieTime_AsStrtotime(t *testing.T) {
	for value, want := range map[string]int64{
		"Thu, 1-Jan-1970 00:00:01 GMT":        1,
		"THU, 01 JAN 1970 00:00:01 GMT":       1,
		"Thu, 01 Jan 70 00:00:01 GMT":         1,
		"Thu, 01 Jan 1970":                    0,
		"Thu, 01 Jan 2099 00:00:01 +00:00":    4070908801,
		"1-Jan-2099":                          4070908800,
		"Thu, 01  Jan  2015  00:00:01  GMT":   1420070401,
		"Thu, 01 Jan 2015 00:00:01 GMT+0200":  1420063201,
		"Wed, 21 Oct 2015 07:28:00 GMT+00:00": 1445412480,
		"2001-01-01 10:00:00":                 978343200,
	} {
		if got, ok := cookieTime(value); !ok || got != want {
			t.Errorf("%q: %d, %v, want %d", value, got, ok, want)
		}
	}
}
