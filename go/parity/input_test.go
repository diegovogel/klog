package parity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The request-limit and input-shape cases of architecture 13.7 that a
// guest can reach, on the login form: the cumulative key limit of
// TransformsRequest (2.5), the multipart rules PHP's rfc1867 parser
// decides (2.5 steps 1 to 3), the 1,000-field limits, a JSON body on a
// form row, and array-shaped input read back as old input.

// part is one part of a hand-built multipart body. A file part has a
// filename; noName leaves the name out of Content-Disposition.
type part struct {
	name, value, filename string
	noName                bool
	noDisposition         bool // no Content-Disposition header at all
}

func multipartBody(t *testing.T, parts ...part) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, p := range parts {
		cd := "form-data"
		if !p.noName {
			cd += fmt.Sprintf(`; name="%s"`, p.name)
		}
		if p.filename != "" {
			cd += fmt.Sprintf(`; filename="%s"`, p.filename)
		}
		h := textproto.MIMEHeader{"Content-Disposition": {cd}}
		if p.noDisposition {
			h = textproto.MIMEHeader{"Content-Type": {"text/plain"}}
		}
		if p.filename != "" {
			h.Set("Content-Type", "text/plain")
		}
		pw, err := w.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pw.Write([]byte(p.value)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &b, w.FormDataContentType()
}

func inputApp(t *testing.T) *harness.Instance {
	t.Helper()
	harness.GoFrom(t, 3)
	t.Parallel()
	return harness.New(t, harness.Options{})
}

// oldEmail loads the login page and returns its email field's value.
func oldEmail(t *testing.T, c *harness.Client) string {
	t.Helper()
	r := c.Get("/login")
	wantStatus(t, r, 200)
	return emailValue(t, r.Body)
}

func emailValue(t *testing.T, page string) string {
	t.Helper()
	start := strings.Index(page, `id="email"`)
	if start < 0 {
		t.Fatalf("no email field on /login\n%.600s", page)
	}
	rest := page[start:]
	i := strings.Index(rest, `value="`)
	if i < 0 {
		t.Fatalf("no value on the email field")
	}
	rest = rest[i+len(`value="`):]
	return rest[:strings.Index(rest, `"`)]
}

// TransformsRequest (TrimStrings, ConvertEmptyStringsToNull) answers 413
// when the keys of the query and the body add up to more than 20 MiB,
// counting each nested key with its dotted prefix, before routing, the
// session and the security headers.
func TestInput_CumulativeKeySizeOver20MiBIs413(t *testing.T) {
	app := inputApp(t)
	golden := errorGolden(t)
	big := strings.Repeat("k", 21<<20)
	var many strings.Builder
	for i := range 1000 {
		fmt.Fprintf(&many, "%s%d=v&", strings.Repeat("k", 21<<10), i)
	}
	form := func(body string) call {
		return call{method: "POST", path: "/login", body: strings.NewReader(body),
			header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}}
	}
	var names []part
	for i := range 700 {
		names = append(names, part{name: fmt.Sprintf("%s%d", strings.Repeat("k", 30<<10), i), value: "v"})
	}
	mpBody, mpType := multipartBody(t, names...)
	jsonCall := func(method string) call {
		return call{method: method, path: "/login", body: strings.NewReader(`{"` + big + `":1}`),
			header: map[string]string{"Content-Type": "application/json"}}
	}
	for _, tc := range []struct {
		name string
		k    call
	}{
		{"one 21 MiB key", form(big + "=v")},
		{"a key with no value", form(big)},
		{"1000 keys of 21 KiB", form(many.String())},
		{"a nested key", form("a[" + big + "]=v")},
		{"a JSON key", jsonCall("POST")},
		{"a JSON key on a GET", jsonCall("GET")},
		{"multipart field names", call{method: "POST", path: "/login", body: bytes.NewReader(mpBody.Bytes()),
			header: map[string]string{"Content-Type": mpType}}},
		{"an unknown path", call{method: "POST", path: "/no-such-page", body: strings.NewReader(big + "=v"),
			header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}}},
	} {
		for variant, accept := range map[string]string{"html": acceptHTML, "json": acceptJSON} {
			t.Run(tc.name+" ("+variant+")", func(t *testing.T) {
				k := tc.k
				k.header = map[string]string{"Accept": accept}
				for h, v := range tc.k.header {
					k.header[h] = v
				}
				if s, ok := tc.k.body.(io.Seeker); ok {
					s.Seek(0, io.SeekStart)
				}
				r := send(t, app, app.NewClient(t), k)
				wantStatus(t, r, 413)
				wantSecurityHeaders(t, r, false)
				wantNoCookie(t, r, "klog_session")
				wantNoCookie(t, r, "klog-session")
				if variant == "html" {
					if want := golden["413 content length over post_max_size (html)"].Body; r.Body != want {
						t.Errorf("body differs from the 413 page\n%.400s", r.Body)
					}
				} else {
					var msg struct{ Message string }
					if err := json.Unmarshal([]byte(r.Body), &msg); err != nil || msg.Message != "The cumulative size of the input keys is too large." {
						t.Errorf("body %.300q", r.Body)
					}
				}
			})
		}
	}

	// Under the limit, the request goes on to the token check.
	r := send(t, app, app.NewClient(t), form(strings.Repeat("k", 10<<20)+"=v"))
	wantStatus(t, r, 419)
}

// PHP parses the whole multipart body before Laravel runs, so the token is
// the last _token text part; a file part named _token is not input.
func TestInput_MultipartTokenIsTheLastTextPart(t *testing.T) {
	app := inputApp(t)
	for _, tc := range []struct {
		name  string
		parts func(token string) []part
		xcsrf bool
		want  int
	}{
		{"a later bad token wins", func(tok string) []part {
			return []part{{name: "_token", value: tok}, {name: "email", value: "zz"}, {name: "_token", value: "bad"}}
		}, false, 419},
		{"a later good token wins", func(tok string) []part {
			return []part{{name: "_token", value: "bad"}, {name: "_token", value: tok}, {name: "email", value: "zz"}}
		}, false, 302},
		{"an empty token then a good one", func(tok string) []part {
			return []part{{name: "_token", value: ""}, {name: "_token", value: tok}, {name: "email", value: "zz"}}
		}, false, 302},
		{"a good token then an empty one", func(tok string) []part {
			return []part{{name: "_token", value: tok}, {name: "_token", value: ""}, {name: "email", value: "zz"}}
		}, false, 419},
		{"a file named _token and the header", func(tok string) []part {
			return []part{{name: "_token", value: "x", filename: "x.txt"}, {name: "email", value: "zz"}}
		}, true, 302},
		{"a bad token after a file", func(tok string) []part {
			return []part{{name: "_token", value: tok}, {name: "f", value: "abc", filename: "a.txt"}, {name: "_token", value: "bad"}}
		}, false, 419},
		{"a good token after a file", func(tok string) []part {
			return []part{{name: "_token", value: "bad"}, {name: "f", value: "abc", filename: "a.txt"}, {name: "_token", value: tok}, {name: "email", value: "zz"}}
		}, false, 302},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := app.NewClient(t)
			token := c.Token("/login")
			body, ct := multipartBody(t, tc.parts(token)...)
			header := map[string]string{"Content-Type": ct}
			if tc.xcsrf {
				header["X-CSRF-TOKEN"] = token
			}
			r := send(t, app, c, call{method: "POST", path: "/login", header: header, body: body})
			wantStatus(t, r, tc.want)
			if tc.want == 302 {
				wantRedirect(t, r, "/login")
			}
		})
	}
}

// rfc1867.c stops parsing at a part with neither a name nor a filename
// ("File Upload Mime headers garbled"), keeping what came before it.
func TestInput_MultipartPartWithoutANameEndsTheBody(t *testing.T) {
	app := inputApp(t)
	t.Run("before the token", func(t *testing.T) {
		c := app.NewClient(t)
		body, ct := multipartBody(t, part{noName: true, value: "q"}, part{name: "_token", value: c.Token("/login")}, part{name: "email", value: "zz"})
		wantStatus(t, send(t, app, c, call{method: "POST", path: "/login", header: map[string]string{"Content-Type": ct}, body: body}), 419)
	})
	t.Run("after the token", func(t *testing.T) {
		c := app.NewClient(t)
		body, ct := multipartBody(t, part{name: "_token", value: c.Token("/login")}, part{noName: true, value: "q"}, part{name: "email", value: "zz"})
		wantRedirect(t, send(t, app, c, call{method: "POST", path: "/login", header: map[string]string{"Content-Type": ct}, body: body}), "/login")
		page := c.Get("/login")
		wantText(t, page, "The email field is required.")
	})
	t.Run("a nameless file part", func(t *testing.T) {
		c := app.NewClient(t)
		body, ct := multipartBody(t, part{name: "_token", value: c.Token("/login")}, part{noName: true, value: "q", filename: "q.txt"}, part{name: "email", value: "zz"})
		wantRedirect(t, send(t, app, c, call{method: "POST", path: "/login", header: map[string]string{"Content-Type": ct}, body: body}), "/login")
		if got := oldEmail(t, c); got != "zz" {
			t.Errorf("old email %q, want zz", got)
		}
	})
}

// rfc1867.c skips a part that has no Content-Disposition header and reads
// on, so the parts after it still count.
func TestInput_MultipartPartWithoutADispositionIsSkipped(t *testing.T) {
	app := inputApp(t)
	for _, tc := range []struct {
		name  string
		parts func(token string) []part
	}{
		{"before the token", func(tok string) []part {
			return []part{{noDisposition: true, value: "q"}, {name: "_token", value: tok}, {name: "email", value: "zz"}}
		}},
		{"after the token", func(tok string) []part {
			return []part{{name: "_token", value: tok}, {noDisposition: true, value: "q"}, {name: "email", value: "zz"}}
		}},
		{"1,100 of them before the token, which do not count toward the part limit", func(tok string) []part {
			parts := make([]part, 0, 1102)
			for range 1100 {
				parts = append(parts, part{noDisposition: true, value: "q"})
			}
			return append(parts, part{name: "_token", value: tok}, part{name: "email", value: "zz"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := app.NewClient(t)
			body, ct := multipartBody(t, tc.parts(c.Token("/login"))...)
			wantRedirect(t, send(t, app, c, call{method: "POST", path: "/login", header: map[string]string{"Content-Type": ct}, body: body}), "/login")
			if got := oldEmail(t, c); got != "zz" {
				t.Errorf("old email %q, want zz", got)
			}
		})
	}
}

// PHP keeps the first 1,000 fields of a source (max_input_vars); a
// urlencoded body also keeps the field that crosses the limit.
func TestInput_FieldsPastTheLimit(t *testing.T) {
	app := inputApp(t)
	fill := func(n int) url.Values {
		v := url.Values{}
		for i := range n {
			v.Set(fmt.Sprintf("f%04d", i), "x")
		}
		return v
	}
	encode := func(v url.Values, tail string) string { return v.Encode() + "&" + tail }
	for _, tc := range []struct {
		name  string
		k     func(token string) call
		want  int
		email string
	}{
		{"token as the 1,001st body field", func(tok string) call {
			return call{method: "POST", path: "/login", body: strings.NewReader(encode(fill(999), "email=zz&_token="+url.QueryEscape(tok))),
				header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}}
		}, 302, "zz"},
		{"token as the 1,002nd body field", func(tok string) call {
			return call{method: "POST", path: "/login", body: strings.NewReader(encode(fill(1000), "email=zz&_token="+url.QueryEscape(tok))),
				header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}}
		}, 419, ""},
		{"token as the 1,001st query field", func(tok string) call {
			return call{method: "POST", path: "/login?" + encode(fill(1000), "_token="+url.QueryEscape(tok)), form: url.Values{"email": {"zz"}}}
		}, 419, ""},
		{"token as the 1,000th query field", func(tok string) call {
			return call{method: "POST", path: "/login?" + encode(fill(999), "_token="+url.QueryEscape(tok)), form: url.Values{"email": {"zz"}}}
		}, 302, "zz"},
		{"a JSON body on a form row", func(tok string) call {
			return call{method: "POST", path: "/login", body: strings.NewReader(`{"_token":"` + tok + `","email":"zz"}`),
				header: map[string]string{"Content-Type": "application/json", "Accept": acceptHTML}}
		}, 302, "zz"},
		{"1,002 multipart fields", func(tok string) call {
			parts := []part{{name: "_token", value: tok}}
			for i := range 1001 {
				parts = append(parts, part{name: fmt.Sprintf("f%04d", i), value: "x"})
			}
			parts = append(parts, part{name: "email", value: "zz"})
			body, ct := multipartBody(t, parts...)
			return call{method: "POST", path: "/login", body: body, header: map[string]string{"Content-Type": ct}}
		}, 302, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := app.NewClient(t)
			r := send(t, app, c, tc.k(c.Token("/login")))
			wantStatus(t, r, tc.want)
			if tc.want == 302 {
				if got := oldEmail(t, c); got != tc.email {
					t.Errorf("old email %q, want %q", got, tc.email)
				}
			}
		})
	}
}

// Array-shaped input fails the login form's string rules and comes back as
// old input; the page then prints an empty email field (D45) and checks
// "Stay logged in" for a non-empty array, as PHP's truthiness does.
func TestInput_ArrayShapedOldInputOnTheLoginForm(t *testing.T) {
	app := inputApp(t)
	for _, tc := range []struct {
		name   string
		form   string
		check  bool
		errMsg string
	}{
		{"email[]", "email[]=a&password=b", false, "The email field must be a string."},
		{"email with string keys", "email[x][y]=a&password=b", false, "The email field must be a string."},
		{"remember[]", "email=zz&password=&remember[]=1", true, "The password field is required."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := app.NewClient(t)
			token := c.Token("/login")
			r := send(t, app, c, call{method: "POST", path: "/login", body: strings.NewReader(tc.form + "&_token=" + url.QueryEscape(token)),
				header: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}})
			wantRedirect(t, r, "/login")
			page := c.Get("/login")
			wantStatus(t, page, 200)
			wantText(t, page, tc.errMsg)
			checked := strings.Contains(page.Body, "checked")
			if checked != tc.check {
				t.Errorf("remember checked = %v, want %v", checked, tc.check)
			}
			if tc.name != "remember[]" {
				if got := emailValue(t, page.Body); got != "" {
					t.Errorf("email field %q, want empty", got)
				}
			}
		})
	}
}

// A JSON login that asks for HTML is redirected back with its old input
// flashed as the JSON gave it; the login form prints old('email') only
// when it is a string.
func TestInput_NonStringOldEmailFromAJSONBody(t *testing.T) {
	app := inputApp(t)
	for _, tc := range []struct{ name, email, want string }{
		{"a number", `123`, ""},
		{"a float", `1.5`, ""},
		{"true", `true`, ""},
		{"false", `false`, ""},
		{"null", `null`, ""},
		{"an object", `{"a":"b"}`, ""},
		{"a string", `"zz"`, "zz"},
		{"a numeric string", `"123"`, "123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := app.NewClient(t)
			body := `{"_token":"` + c.Token("/login") + `","email":` + tc.email + `,"password":""}`
			r := send(t, app, c, call{method: "POST", path: "/login", body: strings.NewReader(body),
				header: map[string]string{"Content-Type": "application/json", "Accept": acceptHTML}})
			wantRedirect(t, r, "/login")
			if got := oldEmail(t, c); got != tc.want {
				t.Errorf("email field %q, want %q", got, tc.want)
			}
		})
	}
}

// rfc1867.c finds the boundary by searching the Content-Type for
// "boundary" (case-sensitive, else not) and taking what follows the next
// "=", up to a closing quote or else the first ',' or ';'. With no usable
// boundary, or a body it cannot parse, $_POST is empty but Laravel still
// merges the query, so a query _token passes CSRF and the query's email
// comes back as old input.
func TestInput_MalformedMultipartKeepsTheQuery(t *testing.T) {
	app := inputApp(t)
	body := func(boundary string) string {
		return "--" + boundary + "\r\nContent-Disposition: form-data; name=\"email\"\r\n\r\nbb\r\n--" + boundary + "--\r\n"
	}
	for _, tc := range []struct {
		name, ct, body, email string
		d47                   bool
	}{
		{"no boundary", "multipart/form-data", body("abc"), "qq", false},
		{"no = after boundary", "multipart/form-data; boundary", body("abc"), "qq", false},
		{"no boundary parameter", "multipart/form-data; xx=y", body("abc"), "qq", false},
		{"an unterminated quote", `multipart/form-data; boundary="abc`, body("abc"), "qq", false},
		{"an empty boundary and a garbage body", "multipart/form-data; boundary=", "garbage", "qq", false},
		{"a garbage body", "multipart/form-data; boundary=abc", "garbage", "qq", false},
		{"an empty body", "multipart/form-data; boundary=abc", "", "qq", false},
		{"RFC 2231 is not decoded", "multipart/form-data; boundary*=utf-8''abc", body("abc"), "qq", false},
		{"the space after = is kept", "multipart/form-data; boundary = abc", body("abc"), "qq", false},
		{"the space after = is part of the boundary", "multipart/form-data; boundary = abc", body(" abc"), "bb", false},
		{"RFC 2231 left encoded is the boundary", "multipart/form-data; boundary*=utf-8''abc", body("utf-8''abc"), "bb", false},
		{"a space in the boundary", "multipart/form-data; boundary=abc def", body("abc def"), "bb", false},
		{"a longer parameter name", "multipart/form-data; xboundary=abc", body("abc"), "bb", false},
		{"a comma after the media type", "multipart/form-data, boundary=abc", body("abc"), "bb", false},
		{"an upper-case parameter name", "multipart/form-data; BOUNDARY=abc", body("abc"), "bb", false},
		{"a duplicate boundary", "multipart/form-data; boundary=abc; boundary=def", body("abc"), "bb", false},
		{"a garbage parameter first", "multipart/form-data; ===; boundary=abc", body("abc"), "bb", false},
		{"a boundary cut at a comma", "multipart/form-data; boundary=abc,def", body("abc"), "bb", false},
		{"invalid UTF-8 before an upper-case BOUNDARY", "multipart/form-data; " + strings.Repeat("\xff", 10) + " BOUNDARY", body("abc"), "qq", false},
		{"invalid UTF-8 before an upper-case BOUNDARY=", "multipart/form-data; x=" + strings.Repeat("\xff", 10) + "; BOUNDARY=abc; y=zzz", body("abc"), "bb", false},
		{"a letter that grows when lowercased", "multipart/form-data; x=\u023a\u023a; BOUNDARY=abc", body("abc"), "bb", false},
		{"a character RFC 2046 forbids", "multipart/form-data; boundary=a@b", body("a@b"), "bb", false},
		{"a quoted boundary with a ;", `multipart/form-data; boundary="a;b"; x=y`, body("a;b"), "bb", false},
		{"an empty boundary", "multipart/form-data; boundary=", body(""), "bb", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.d47 && app.Target == harness.TargetGo {
				t.Skip("D47: Go's mime/multipart refuses an empty boundary, so Go reads no part")
			}
			c := app.NewClient(t)
			r := send(t, app, c, call{method: "POST", path: "/login?_token=" + url.QueryEscape(c.Token("/login")) + "&email=qq",
				header: map[string]string{"Content-Type": tc.ct}, body: strings.NewReader(tc.body)})
			wantRedirect(t, r, "/login")
			if got := oldEmail(t, c); got != tc.email {
				t.Errorf("old email %q, want %q", got, tc.email)
			}
		})
	}
}
