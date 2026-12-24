package web_test

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
	"github.com/diegovogel/klog/internal/web"
)

// smallLimits shrinks the body limits so tests stay small.
func smallLimits(maxRequest, memory, spool, part int64) testkit.Option {
	return testkit.WithConfig(func(c *config.Config) {
		c.Uploads.MaxRequestSize = maxRequest
		c.Uploads.BodyMemoryBudget = memory
		c.Uploads.SpoolDiskBudget = spool
		c.Uploads.PartMaxSize = part
	})
}

// inputRow is a test-only POST row that keeps the input it got.
func inputRow(got *validate.Input, gate <-chan struct{}) web.Route {
	return web.Route{Method: "POST", Pattern: "/in", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
		if gate != nil {
			<-gate
		}
		*got = rq.Input.Clone()
		_, err := w.Write([]byte("ok"))
		return err
	}}
}

func TestBody_ChunkedTransferOverLimit(t *testing.T) {
	for _, c := range []struct {
		name, contentType string
		body              func(token string) string
	}{
		{"urlencoded", "application/x-www-form-urlencoded", func(token string) string {
			return "_token=" + token + "&a=" + strings.Repeat("x", 4096)
		}},
		{"json", "application/json", func(string) string { return `{"a":"` + strings.Repeat("x", 4096) + `"}` }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
			var got validate.Input
			cl := client(t, a, inputRow(&got, nil))
			r := cl.Request(http.MethodPost, "/in", strings.NewReader(c.body(cl.Token())))
			r.ContentLength = -1
			r.Header.Set("Content-Type", c.contentType)
			r.Header.Set("Accept", jsonAccept)
			res := cl.Do(r).Status(413)
			expectMessage(t, res, "The POST data is too large.")
			if hasSecurityHeaders(res.Header) {
				t.Error("the 413 carries security headers")
			}
		})
	}
	t.Run("multipart", func(t *testing.T) {
		a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
		var got validate.Input
		cl := client(t, a, inputRow(&got, nil))
		body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(cl.Token())},
			testkit.Part{Name: "f", Filename: "a.bin", Body: bytes.Repeat([]byte("y"), 4096)})
		r := cl.Request(http.MethodPost, "/in", bytes.NewReader(body))
		r.ContentLength = -1
		r.Header.Set("Content-Type", ct)
		cl.Do(r).Status(413)
	})
	t.Run("multipart answered before the rest is read", func(t *testing.T) {
		a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
		var got validate.Input
		cl := client(t, a, inputRow(&got, nil))
		// No token: the CSRF answer comes before the file part is read,
		// and the drain at the bound turns it into the 413.
		body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte("wrong")},
			testkit.Part{Name: "f", Filename: "a.bin", Body: bytes.Repeat([]byte("y"), 4096)})
		r := cl.Request(http.MethodPost, "/in", bytes.NewReader(body))
		r.ContentLength = -1
		r.Header.Set("Content-Type", ct)
		cl.Do(r).Status(413)
	})
	t.Run("Content-Length over the limit", func(t *testing.T) {
		a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
		cl := a.Client(t)
		r := cl.Request(http.MethodPost, "/login", strings.NewReader("a=b"))
		r.ContentLength = 4096
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := cl.Do(r).Status(413)
		if hasSecurityHeaders(res.Header) {
			t.Error("the 413 carries security headers")
		}
	})
}

// TestBody_ChunkedOversizeOfAnyType: the bound holds for a body without
// Content-Length whatever its type, method or route (2.5), as PHP-FPM's
// ValidatePostSize answered every body nginx buffered by its length, before
// routing, the session and the security headers: one no step reads (no
// Content-Type, text/plain, octet-stream, a form type on a GET), and a
// multipart body answered before its body step (a 404, a 405, a public
// file, the cross-origin 419). Under the bound the answers are the usual.
func TestBody_ChunkedOversizeOfAnyType(t *testing.T) {
	a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	token := cl.Token()
	mpBody, mpType := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(token)},
		testkit.Part{Name: "f", Filename: "a.bin", Body: bytes.Repeat([]byte("y"), 4096)})
	send := func(method, path, contentType string, body []byte, header ...string) *testkit.Response {
		t.Helper()
		r := cl.Request(method, path, bytes.NewReader(body))
		r.ContentLength = -1
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		r.Header.Set("Accept", jsonAccept)
		r.Header.Set("X-CSRF-TOKEN", token)
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		return cl.Do(r)
	}
	expect := func(name string, res *testkit.Response, status int) {
		t.Helper()
		if res.Code != status {
			t.Errorf("%s: status %d, want %d; body: %.200s", name, res.Code, status, res.Body)
			return
		}
		if status != 413 {
			return
		}
		if !bytes.Contains(res.Body, []byte(`"The POST data is too large."`)) {
			t.Errorf("%s: body %.200s", name, res.Body)
		}
		for k := range res.Header {
			if k != "Content-Type" && k != "Cache-Control" {
				t.Errorf("%s: the 413 carries %s: %q", name, k, res.Header.Get(k))
			}
		}
	}
	rows := []struct {
		method, path string
		under        int // the status of the same request under the bound
	}{
		{"POST", "/in", 200},
		{"GET", "/login", 200},
		{"POST", "/no-such-page", 404},
		{"GET", "/no-such-page", 404},
		{"POST", "/offline", 405},
		{"OPTIONS", "/login", 200},
		{"POST", "/robots.txt", 200},
	}
	for _, ct := range []string{"", "text/plain", "application/octet-stream", "application/x-www-form-urlencoded"} {
		for _, row := range rows {
			if ct == "application/x-www-form-urlencoded" && row.method == "POST" {
				continue // read before routing (TestBody_ChunkedTransferOverLimit)
			}
			name := fmt.Sprintf("%s %s %q", row.method, row.path, ct)
			expect(name, send(row.method, row.path, ct, bytes.Repeat([]byte("x"), 4096)), 413)
			expect(name+" under the bound", send(row.method, row.path, ct, bytes.Repeat([]byte("x"), 1000)), row.under)
		}
	}
	for _, path := range []string{"/no-such-page", "/offline", "/robots.txt"} {
		expect("multipart POST "+path, send("POST", path, mpType, mpBody), 413)
	}
	expect("multipart cross-origin", send("POST", "/in", mpType, mpBody, "Sec-Fetch-Site", "cross-site"), 413)
	small, smallType := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(token)})
	expect("multipart cross-origin under the bound", send("POST", "/in", smallType, small, "Sec-Fetch-Site", "cross-site"), 419)
}

func TestInput_QueryMergedUnderBody(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	cl.Post("/in?a=query&b=query", url.Values{"a": {"body"}}).Status(200)
	if v, _ := got.String("a"); v != "body" {
		t.Errorf("a = %q, want the body's", v)
	}
	if v, _ := got.String("b"); v != "query" {
		t.Errorf("b = %q, want the query's", v)
	}
	r := cl.Request(http.MethodPost, "/in?_token="+url.QueryEscape(cl.Token()), strings.NewReader("x=1"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cl.Do(r).Status(200)
}

func TestInput_BodyKinds(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	var srv *web.Server
	srv = server(t, a, inputRow(&got, nil),
		web.Route{Method: "GET", Pattern: "/in", Access: web.Public, Handle: func(w http.ResponseWriter, rq *web.Request) error {
			got = rq.Input.Clone()
			return nil
		}},
		web.Route{Method: "PATCH", Pattern: "/in", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
			got = rq.Input.Clone()
			return srv.Redirect(w, rq, "/")
		}})
	cl := testkit.NewClient(t, a, srv)
	token := cl.Token()

	t.Run("a JSON body carrying _token and _method on a form row", func(t *testing.T) {
		r := cl.Request(http.MethodPost, "/in", strings.NewReader(`{"_token":"`+token+`","_method":"PATCH","x":"1"}`))
		r.Header.Set("Content-Type", "application/json")
		cl.Do(r).RedirectsTo("/")
		if v, _ := got.String("x"); v != "1" {
			t.Errorf("input %v", got.Keys())
		}
	})
	// PHP 8.4 and later parse a PATCH body as a POST's (Symfony's
	// createFromGlobals calls request_parse_body), so a body without
	// Content-Type is empty and a multipart one is read (input_shape.json).
	t.Run("a PATCH without Content-Type is empty input", func(t *testing.T) {
		r := cl.Request(http.MethodPatch, "/in", strings.NewReader("_token="+url.QueryEscape(token)+"&y=2"))
		cl.Do(r).Status(419)
	})
	t.Run("a urlencoded PATCH is read", func(t *testing.T) {
		r := cl.Request(http.MethodPatch, "/in", strings.NewReader("_token="+url.QueryEscape(token)+"&y=2"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		cl.Do(r).RedirectsTo("/")
		if v, _ := got.String("y"); v != "2" {
			t.Errorf("input %v", got.Keys())
		}
	})
	t.Run("a multipart PATCH is read", func(t *testing.T) {
		body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(token)}, testkit.Part{Name: "z", Body: []byte("3")})
		r := cl.Request(http.MethodPatch, "/in", bytes.NewReader(body))
		r.Header.Set("Content-Type", ct)
		cl.Do(r).RedirectsTo("/")
		if v, _ := got.String("z"); v != "3" {
			t.Errorf("input %v", got.Keys())
		}
	})
	t.Run("a GET reads a JSON body", func(t *testing.T) {
		r := cl.Request(http.MethodGet, "/in?q=1", strings.NewReader(`{"a":"1"}`))
		r.Header.Set("Content-Type", "application/json")
		cl.Do(r).Status(200)
		if v, _ := got.String("a"); v != "1" || !got.Has("q") {
			t.Errorf("input %v", got.Keys())
		}
	})
	t.Run("a JSON body json_decode refuses is empty", func(t *testing.T) {
		r := cl.Request(http.MethodPost, "/in?q=1", strings.NewReader(`{"a":1}x`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-TOKEN", token)
		cl.Do(r).Status(200)
		if got.Len() != 1 || !got.Has("q") {
			t.Errorf("input %v", got.Keys())
		}
	})
}

func TestInput_FieldsPastThe1000thIgnored(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	form := url.Values{}
	for i := range 1100 {
		form.Set(fmt.Sprintf("f%04d", i), "x")
	}
	var q []string
	for i := range 1001 {
		q = append(q, fmt.Sprintf("q%04d=x", i))
	}
	r := cl.Request(http.MethodPost, "/in?"+strings.Join(q, "&"), strings.NewReader("_token="+url.QueryEscape(cl.Token())+"&"+form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cl.Do(r).Status(200)
	body, query := 0, 0
	for _, k := range got.Keys() {
		switch k[0] {
		case 'f':
			body++
		case 'q':
			query++
		}
	}
	// A urlencoded body keeps the field past max_input_vars (add_post_var
	// stores it before it stops), a query string does not.
	if body != 1000 || query != 1000 {
		t.Errorf("%d body fields and %d query fields, want 1,000 (the token is the first of 1,001) and 1,000", body, query)
	}
}

func spoolEntries(t *testing.T, a *testkit.App) []string {
	t.Helper()
	var out []string
	root := filepath.Join(a.Config.DataDir, a.SpoolDir())
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && p != root {
			out = append(out, p)
		}
		return nil
	})
	return out
}

func TestMultipart_FilePartsPastTheLimit(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	var spooled []string
	row := web.Route{Method: "POST", Pattern: "/mp", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
		got = rq.Input.Clone()
		spooled = spoolEntries(t, a)
		return nil
	}}
	cl := client(t, a, row)
	countFiles := func() int {
		n := 0
		for _, e := range got.Entries() {
			if e.Value.Kind == validate.KindFile {
				n++
			}
		}
		return n
	}
	for _, n := range []int{21, 150} {
		parts := make([]testkit.Part, n)
		for i := range parts {
			parts[i] = testkit.Part{Name: fmt.Sprintf("f%03d", i), Filename: "a.jpg", ContentType: "image/jpeg", Body: []byte("jpeg")}
		}
		cl.PostMultipart("/mp", parts...).Status(200)
		if want := min(n, 100); countFiles() != want {
			t.Errorf("%d file parts gave %d files, want %d", n, countFiles(), want)
		}
		if len(spooled) == 0 {
			t.Error("nothing was spooled")
		}
		if left := spoolEntries(t, a); len(left) != 0 {
			t.Errorf("spool files left after the request: %v", left)
		}
	}
	parts := make([]testkit.Part, 1200)
	for i := range parts {
		parts[i] = testkit.Part{Name: fmt.Sprintf("t%04d", i), Body: []byte("x")}
	}
	cl.PostMultipart("/mp", parts...).Status(200)
	if got.Len() != 1000 {
		t.Errorf("%d fields, want 1,000 (max_input_vars; parsing stops at 1,100 parts)", got.Len())
	}
}

func TestMultipart_PartOverTheSizeLimit(t *testing.T) {
	a := testkit.New(t, smallLimits(1<<20, 1<<20, 1<<20, 100))
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	cl.PostMultipart("/in",
		testkit.Part{Name: "big", Filename: "big.bin", Body: bytes.Repeat([]byte("z"), 500)},
		testkit.Part{Name: "small", Filename: "small.bin", Body: []byte("ok")},
		testkit.Part{Name: "none", Filename: "", Body: nil},
	).Status(200)
	big, _ := got.Get("big")
	small, _ := got.Get("small")
	if big.File == nil || big.File.Err == nil || big.File.SpoolName != "" {
		t.Errorf("the oversized part: %+v", big.File)
	}
	if small.File == nil || small.File.Err != nil || small.File.Size != 2 || string(small.File.Head) != "ok" {
		t.Errorf("the small part: %+v", small.File)
	}
}

func TestBodyBudget_WaitsWhenShort(t *testing.T) {
	for _, kind := range []string{"memory", "spool"} {
		t.Run(kind, func(t *testing.T) {
			a := testkit.New(t, smallLimits(1024, 1024, 1024, 1024))
			var got validate.Input
			srv := server(t, a, inputRow(&got, nil))
			cl := testkit.NewClient(t, a, srv)
			token := cl.Token()

			// The first request holds the whole budget while its body
			// trickles in.
			pr, pw := io.Pipe()
			first := cl.Request(http.MethodPost, "/in", pr)
			first.ContentLength = 1024
			var firstBody []byte
			if kind == "memory" {
				first.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				firstBody = []byte("_token=" + token + "&a=" + strings.Repeat("x", 1024-len("_token=&a=")-len(token)))
			} else {
				mp := func(n int) ([]byte, string) {
					return testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(token)}, testkit.Part{Name: "f", Filename: "a", Body: bytes.Repeat([]byte("x"), n)})
				}
				empty, _ := mp(0)
				b, ct := mp(1020 - len(empty))
				first.Header.Set("Content-Type", ct)
				firstBody = b
				first.ContentLength = int64(len(b))
			}
			var wg sync.WaitGroup
			wg.Go(func() { cl.Do(first) })
			if _, err := pw.Write(firstBody[:10]); err != nil {
				t.Fatal(err)
			}

			second := cl.Request(http.MethodPost, "/in", strings.NewReader("_token="+url.QueryEscape(token)))
			second.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if kind == "spool" {
				b, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(token)})
				second = cl.Request(http.MethodPost, "/in", bytes.NewReader(b))
				second.Header.Set("Content-Type", ct)
			}
			done := make(chan int, 1)
			go func() { done <- cl.Do(second).Code }()
			select {
			case <-done:
				t.Fatal("the second request did not wait for the budget")
			case <-time.After(100 * time.Millisecond):
			}
			_, _ = pw.Write(firstBody[10:])
			_ = pw.Close()
			select {
			case code := <-done:
				if code != 200 {
					t.Errorf("the second request got %d", code)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the second request never got the budget")
			}
			wg.Wait()
			if m, s := srv.Budgets(); m != 1024 || s != 1024 {
				t.Errorf("budgets left at %d and %d", m, s)
			}
		})
	}
}

func TestBodyBudget_ReleasedOnEveryPath(t *testing.T) {
	a := testkit.New(t, smallLimits(1<<16, 1<<16, 1<<16, 1<<16))
	var got validate.Input
	panicking := web.Route{Method: "POST", Pattern: "/panic", Access: web.Public, Body: web.AnyBody, Handle: func(http.ResponseWriter, *web.Request) error {
		panic("boom")
	}}
	srv := server(t, a, inputRow(&got, nil), panicking)
	cl := testkit.NewClient(t, a, srv)
	token := cl.Token()
	cl.Post("/in", url.Values{"a": {"b"}}).Status(200)
	cl.Post("/in", url.Values{"_token": {"wrong"}}).Status(419)
	cl.Post("/login", url.Values{"email": {"x"}}).Status(302)
	cl.Post("/offline", url.Values{}).Status(405)
	cl.Post("/panic", url.Values{}).Status(500)
	cl.PostMultipart("/in", testkit.Part{Name: "f", Filename: "a", Body: []byte("abc")}).Status(200)
	cl.PostMultipart("/panic", testkit.Part{Name: "f", Filename: "a", Body: []byte("abc")}).Status(500)
	body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte("wrong")}, testkit.Part{Name: "f", Filename: "a", Body: []byte("abc")})
	r := cl.Request(http.MethodPost, "/in", bytes.NewReader(body))
	r.Header.Set("Content-Type", ct)
	cl.Do(r).Status(419)
	r = cl.Request(http.MethodPost, "/in", strings.NewReader("_token="+token+"&a="+strings.Repeat("x", 1<<17)))
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cl.Do(r).Status(413)
	if m, s := srv.Budgets(); m != 1<<16 || s != 1<<16 {
		t.Errorf("budgets left at %d and %d", m, s)
	}
	if left := spoolEntries(t, a); len(left) != 0 {
		t.Errorf("spool files left: %v", left)
	}
}

func TestServe_ShutdownWaitsForRequests(t *testing.T) {
	a := testkit.New(t)
	release := make(chan struct{})
	started := make(chan struct{})
	row := web.Route{Method: "GET", Pattern: "/slow", Access: web.Static, Handle: func(w http.ResponseWriter, _ *web.Request) error {
		close(started)
		<-release
		return nil
	}}
	srv := server(t, a, row)
	cl := testkit.NewClient(t, a, srv)
	var wg sync.WaitGroup
	wg.Go(func() { cl.Get("/slow") })
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(ctx); err == nil {
		t.Error("Shutdown returned while a request ran")
	}
	close(release)
	wg.Wait()
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestBody_ChunkedOverLimitOnAPatchSetsNoCookie(t *testing.T) {
	a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
	cl := a.Client(t)
	r := cl.Request(http.MethodPatch, "/settings/account", strings.NewReader("a="+strings.Repeat("x", 4096)))
	r.ContentLength = -1
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res := cl.Do(r).Status(413)
	if res.Header.Get("Set-Cookie") != "" || hasSecurityHeaders(res.Header) {
		t.Errorf("headers %v", res.Header)
	}
}

// TestInput_JSONNotAnObjectIsEmpty: a JSON body json_decode refuses gives no
// input at all, so the form's keys (here _token) are not read from it, and
// a top-level array gives PHP's (array) cast, keys "0" and up.
func TestInput_JSONNotAnObjectIsEmpty(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	token := cl.Token()
	for _, c := range []struct {
		name, body string
		keys       []string
	}{
		{"a syntax error", `{"_token":"` + token + `",}`, nil},
		{"trailing data", `{"_token":"` + token + `"} {}`, nil},
		{"invalid UTF-8", "{\"_token\":\"" + token + "\",\"a\":\"\xff\"}", nil},
		{"a top-level array", `["` + token + `"]`, []string{"0"}},
		{"a top-level string", `"` + token + `"`, []string{"0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := cl.Request(http.MethodPost, "/in", strings.NewReader(c.body))
			r.Header.Set("Content-Type", "application/json")
			cl.Do(r).Status(419)
			r = cl.Request(http.MethodPost, "/in", strings.NewReader(c.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-CSRF-TOKEN", token)
			got = validate.Input{}
			cl.Do(r).Status(200)
			if keys := got.Keys(); !slices.Equal(keys, c.keys) {
				t.Errorf("input keys %v, want %v", keys, c.keys)
			}
		})
	}
}

// FuzzMultipartPrefix sends a valid multipart prefix (the token part) and
// then arbitrary bytes. Whatever follows, the server answers without
// panicking, never with a 5xx, and leaves no spooled file behind.
func FuzzMultipartPrefix(f *testing.F) {
	f.Add([]byte("--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--B--\r\n"))
	f.Add([]byte("--B\r\nContent-Disposition: form-data; name=\"f\"; filename=\"x\"\r\n\r\nabc"))
	f.Add([]byte("--B\r\nContent-Disposition: form-data; name=\"m[a][]\"; filename=\"\"\r\n\r\n\r\n--B"))
	f.Add([]byte("garbage"))
	f.Add([]byte{})
	// Bare line feeds, a part with no name, a method override, the boundary
	// inside a value, a quoted filename, an epilogue and an endless header.
	f.Add([]byte("--B\nContent-Disposition: form-data; name=\"a\"\n\n1\n--B--\n"))
	f.Add([]byte("--B\r\nContent-Disposition: form-data\r\n\r\n1\r\n--B--"))
	f.Add([]byte("--B\r\nContent-Disposition: form-data; name=\"_method\"\r\n\r\nDELETE\r\n--B--\r\n"))
	f.Add([]byte("--B\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n--Bx\r\n--B junk\r\n--B--"))
	f.Add([]byte("--B\r\nContent-Disposition: form-data; name=\"f\"; filename=\"a;b\\\"c\"\r\n\r\n1\r\n--B--\r\nafter"))
	f.Add([]byte("--B\r\nX: " + strings.Repeat("x", 8<<10)))
	a := testkit.New(f, smallLimits(1<<16, 1<<20, 1<<20, 1<<12))
	var got validate.Input
	srv := server(f, a, inputRow(&got, nil))
	f.Fuzz(func(t *testing.T, rest []byte) {
		cl := testkit.NewClient(t, a, srv)
		prefix := "--B\r\nContent-Disposition: form-data; name=\"_token\"\r\n\r\n" + cl.Token() + "\r\n"
		r := cl.Request(http.MethodPost, "/in", io.MultiReader(strings.NewReader(prefix), bytes.NewReader(rest)))
		r.ContentLength = int64(len(prefix) + len(rest))
		r.Header.Set("Content-Type", "multipart/form-data; boundary=B")
		if res := cl.Do(r); res.Code >= 500 {
			t.Fatalf("status %d: %.300s", res.Code, res.Body)
		}
		left, _ := filepath.Glob(filepath.Join(a.Config.DataDir, a.SpoolDir(), "*", "*"))
		if len(left) != 0 {
			t.Fatalf("spooled files left: %v", left)
		}
	})
}

// A multipart body that stops arriving ends after the idle timeout and
// gives its spool reservation back, so a client that sends headers and
// then nothing cannot hold the budget (2.5).
func TestSpoolBudget_ReleasedWhenAMultipartBodyStalls(t *testing.T) {
	a := testkit.New(t, smallLimits(1024, 1024, 1024, 1024))
	var got validate.Input
	srv := server(t, a, inputRow(&got, nil))
	srv.SetIdleTimeout(200 * time.Millisecond)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	conn, err := (&net.Dialer{}).Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	head := "--b\r\nContent-Disposition: form-data; name=\"f\"; filename=\"a\"\r\n\r\n" + strings.Repeat("x", 100)
	fmt.Fprintf(conn, "POST /in HTTP/1.1\r\nHost: localhost\r\nContent-Type: multipart/form-data; boundary=b\r\nContent-Length: 1024\r\n\r\n%s", head)

	waitFor := func(what string, ok func(spool int64) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, spool := srv.Budgets(); ok(spool) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitFor("the request never took the spool budget", func(spool int64) bool { return spool == 0 })
	waitFor("the stalled body still holds the spool budget", func(spool int64) bool { return spool == 1024 })
	if left := spoolEntries(t, a); len(left) != 0 {
		t.Errorf("spool files left: %v", left)
	}
}

// Two multipart bodies whose text parts together need more than the memory
// budget, each sent in two halves: a request that holds part of the budget
// never waits for more while holding it, so neither waits on the other
// until the read deadline, and a small form body queued behind them is
// answered too (2.5).
func TestBodyBudget_NoWaitWhileHolding(t *testing.T) {
	a := testkit.New(t, smallLimits(256<<10, 256<<10, 4<<20, 256<<10))
	row := web.Route{Method: "POST", Pattern: "/in", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, _ *web.Request) error {
		_, err := w.Write([]byte("ok"))
		return err
	}}
	srv := server(t, a, row)
	ts := httptest.NewServer(srv)
	defer ts.Close()

	const field = 200 << 10
	body := "--b\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n" + strings.Repeat("x", field) + "\r\n--b--\r\n"
	half := len(body) / 2
	done := make(chan string, 3)
	send := func(r io.Reader, n int, ct string) {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/in", r)
		if err != nil {
			done <- err.Error()
			return
		}
		req.ContentLength = int64(n)
		req.Header.Set("Content-Type", ct)
		res, err := ts.Client().Do(req)
		if err != nil {
			done <- err.Error()
			return
		}
		_ = res.Body.Close()
		done <- res.Status
	}
	var writers []*io.PipeWriter
	for range 2 {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		go send(pr, len(body), "multipart/form-data; boundary=b")
		go func() { _, _ = pw.Write([]byte(body[:half])) }()
	}
	// Both hold the text of their first half (three 32 KiB chunks each)
	// before either sends the rest.
	deadline := time.Now().Add(5 * time.Second)
	for {
		if m, _ := srv.Budgets(); m == 256<<10-2*96<<10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the two bodies never held their first halves")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, pw := range writers {
		go func() {
			_, _ = pw.Write([]byte(body[half:]))
			_ = pw.Close()
		}()
	}
	go send(strings.NewReader("a=b"), 3, "application/x-www-form-urlencoded")
	for range 3 {
		select {
		case got := <-done:
			// No session token: every request ends at the CSRF check.
			if !strings.HasPrefix(got, "419") {
				t.Errorf("a request got %s", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the requests wait on each other for the budget")
		}
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		m, s := srv.Budgets()
		if m == 256<<10 && s == 4<<20 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("budgets left at %d and %d", m, s)
		}
	}
}

// TestBody_ChunkedOversizeBeforeEarlyGate is 2.5 step 4: a body without
// Content-Length that a gate answers before it was read to its end is
// drained at the bound first, so an oversized one gets the 413 PHP's
// ValidatePostSize gives, with none of the headers the gate set and no
// session cookie.
func TestBody_ChunkedOversizeBeforeEarlyGate(t *testing.T) {
	oversized := func(cl *testkit.Client, path string) *http.Request {
		body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(cl.Token())},
			testkit.Part{Name: "f", Filename: "a.bin", Body: bytes.Repeat([]byte("y"), 4096)})
		r := cl.Request(http.MethodPost, path, bytes.NewReader(body))
		r.ContentLength = -1
		r.Header.Set("Content-Type", ct)
		return r
	}
	expect413 := func(t *testing.T, res *testkit.Response) {
		t.Helper()
		res.Status(413)
		for k := range res.Header {
			if k != "Content-Type" && k != "Cache-Control" {
				t.Errorf("the 413 carries %s: %q", k, res.Header.Get(k))
			}
		}
	}
	t.Run("signed in to POST /login", func(t *testing.T) {
		a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
		cl := a.Client(t).ActingAs(a.CreateUser(t, "member@example.com", store.RoleMember))
		expect413(t, cl.Do(oversized(cl, "/login")))
	})
	t.Run("throttled", func(t *testing.T) {
		a := testkit.New(t, smallLimits(2048, 1<<20, 1<<20, 1<<20))
		var got validate.Input
		row := inputRow(&got, nil)
		row.Limit = "1"
		cl := client(t, a, row)
		cl.Post("/in", url.Values{"a": {"b"}}).Status(200)
		expect413(t, cl.Do(oversized(cl, "/in")))
	})
}

// TestBody_LateGlobal413CarriesNoGateHeaders: multipart text keys over
// 20 MiB that follow a file part after _token are counted after the gates
// (D46), and the 413 then carries none of the headers a gate set (here the
// throttle's), as PHP's TransformsRequest answers before any of them runs.
func TestBody_LateGlobal413CarriesNoGateHeaders(t *testing.T) {
	a := testkit.New(t, smallLimits(32<<20, 64<<20, 64<<20, 1<<20))
	var got validate.Input
	row := inputRow(&got, nil)
	row.Limit = "5"
	cl := client(t, a, row)
	parts := []testkit.Part{{Name: "_token", Body: []byte(cl.Token())}, {Name: "f", Filename: "a.bin", Body: []byte("y")}}
	for i := range 21 {
		parts = append(parts, testkit.Part{Name: fmt.Sprintf("%d%s", i, strings.Repeat("k", 1<<20)), Body: []byte("v")})
	}
	body, ct := testkit.Multipart(parts...)
	r := cl.Request(http.MethodPost, "/in", bytes.NewReader(body))
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Accept", jsonAccept)
	res := cl.Do(r).Status(413)
	expectMessage(t, res, "The cumulative size of the input keys is too large.")
	for k := range res.Header {
		if k != "Content-Type" && k != "Cache-Control" {
			t.Errorf("the 413 carries %s: %q", k, res.Header.Get(k))
		}
	}
}

// TestIdleBody_DisarmedOnceAReadReturns: the idle watchdog runs only while
// a read of the body waits (2.5). A handler that runs longer than the idle
// timeout after the whole body arrived keeps its request context, and the
// keep-alive connection serves the next request.
func TestIdleBody_DisarmedOnceAReadReturns(t *testing.T) {
	a := testkit.New(t)
	slow := web.Route{Method: "POST", Pattern: "/slow", Access: web.Public, Body: web.AnyBody, Handle: func(w http.ResponseWriter, rq *web.Request) error {
		time.Sleep(300 * time.Millisecond)
		if err := rq.R.Context().Err(); err != nil {
			_, werr := w.Write([]byte("context ended: " + err.Error()))
			return werr
		}
		_, err := w.Write([]byte("ok"))
		return err
	}}
	srv := server(t, a, slow)
	srv.SetIdleTimeout(50 * time.Millisecond)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	cl := testkit.NewClient(t, a, srv)
	body, ct := testkit.Multipart(testkit.Part{Name: "_token", Body: []byte(cl.Token())}, testkit.Part{Name: "a", Body: []byte("b")})
	cookie := cl.Request(http.MethodPost, "/slow", nil).Header.Get("Cookie")

	conn, err := (&net.Dialer{}).Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	br := bufio.NewReader(conn)
	for i := range 2 {
		fmt.Fprintf(conn, "POST /slow HTTP/1.1\r\nHost: localhost\r\nCookie: %s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s", cookie, ct, len(body), body)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		res, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		got, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != 200 || string(got) != "ok" {
			t.Fatalf("request %d: %d %.120q", i+1, res.StatusCode, got)
		}
	}
}

// TestMultipart_PartWithoutADispositionIsSkipped: rfc1867.c skips a part
// with no Content-Disposition header and reads on; only a disposition with
// neither a name nor a filename ends the parse.
func TestMultipart_PartWithoutADispositionIsSkipped(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	raw := func(headers string) string {
		return "--B\r\n" + headers + "\r\n\r\nq\r\n"
	}
	field := func(name, value string) string {
		return "--B\r\nContent-Disposition: form-data; name=\"" + name + "\"\r\n\r\n" + value + "\r\n"
	}
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"no disposition before the token", raw("Content-Type: text/plain") + field("_token", cl.Token()) + field("a", "b") + "--B--\r\n", []string{"_token", "a"}},
		{"no disposition after the token", field("_token", cl.Token()) + raw("Content-Type: text/plain") + field("a", "b") + "--B--\r\n", []string{"_token", "a"}},
		{"a disposition without a name ends the parse", field("_token", cl.Token()) + raw("Content-Disposition: form-data") + field("a", "b") + "--B--\r\n", []string{"_token"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got = validate.Input{}
			r := cl.Request(http.MethodPost, "/in", strings.NewReader(c.body))
			r.Header.Set("Content-Type", "multipart/form-data; boundary=B")
			cl.Do(r).Status(200)
			if keys := got.Keys(); !slices.Equal(keys, c.want) {
				t.Errorf("input keys %v, want %v", keys, c.want)
			}
		})
	}
}

// TestMultipart_BoundaryAsPHPFindsIt: rfc1867.c finds the boundary by
// searching the Content-Type for "boundary" and taking what follows the
// next "=", so it reads bodies RFC 2046 parsing refuses and refuses some it
// would read. With no usable boundary PHP parses no part, but Laravel still
// merges the query (multipart_malformed in the parity suite).
func TestMultipart_BoundaryAsPHPFindsIt(t *testing.T) {
	a := testkit.New(t)
	var got validate.Input
	cl := client(t, a, inputRow(&got, nil))
	token := url.QueryEscape(cl.Token())
	body := func(boundary string) string {
		return "--" + boundary + "\r\nContent-Disposition: form-data; name=\"email\"\r\n\r\nbody\r\n--" + boundary + "--\r\n"
	}
	for _, c := range []struct {
		name, ct, body, want string
	}{
		{"no boundary", "multipart/form-data", body("abc"), "query"},
		{"an empty boundary", "multipart/form-data; boundary=", body("abc"), "query"},
		{"no = after boundary", "multipart/form-data; boundary", body("abc"), "query"},
		{"an unterminated quote", `multipart/form-data; boundary="abc`, body("abc"), "query"},
		{"a garbage body", "multipart/form-data; boundary=abc", "garbage", "query"},
		{"a space in the boundary", "multipart/form-data; boundary=abc def", body("abc def"), "body"},
		{"a longer parameter name", "multipart/form-data; xboundary=abc", body("abc"), "body"},
		{"a comma after the media type", "multipart/form-data, boundary=abc", body("abc"), "body"},
		{"a duplicate boundary", "multipart/form-data; boundary=abc; boundary=def", body("abc"), "body"},
		{"RFC 2231 left encoded", "multipart/form-data; boundary*=utf-8''abc", body("utf-8''abc"), "body"},
		{"a space after =", "multipart/form-data; boundary = abc", body(" abc"), "body"},
		{"a quoted boundary with a ;", `multipart/form-data; boundary="a;b"; x=y`, body("a;b"), "body"},
		{"a boundary cut at a comma", "multipart/form-data; boundary=abc,def", body("abc"), "body"},
		{"invalid UTF-8 before an upper-case BOUNDARY", "multipart/form-data; " + strings.Repeat("\xff", 10) + " BOUNDARY", body("abc"), "query"},
		{"invalid UTF-8 before an upper-case BOUNDARY=", "multipart/form-data; x=" + strings.Repeat("\xff", 10) + "; BOUNDARY=abc; y=zzz", body("abc"), "body"},
		{"a letter that grows when lowercased", "multipart/form-data; x=\u023a\u023a; BOUNDARY=abc", body("abc"), "body"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got = validate.Input{}
			r := cl.Request(http.MethodPost, "/in?_token="+token+"&email=query", strings.NewReader(c.body))
			r.Header.Set("Content-Type", c.ct)
			cl.Do(r).Status(200)
			if v, _ := got.String("email"); v != c.want {
				t.Errorf("email %q, want %q (input %v)", v, c.want, got.Keys())
			}
		})
	}
}

// TestBodyBudget_JSONValuesCharged (D71): a JSON body holds the memory
// budget for its bytes and 1 KiB for each value it parsed into, while the
// request runs; one whose values could never fit the budget is a 500
// before the session starts, parsed no further. Both give everything back.
func TestBodyBudget_JSONValuesCharged(t *testing.T) {
	const memory = 1 << 16 // 64 values
	a := testkit.New(t, smallLimits(1<<16, memory, 1<<16, 1<<16))
	var got validate.Input
	gate := make(chan struct{})
	srv := server(t, a, inputRow(&got, gate))
	cl := testkit.NewClient(t, a, srv)
	token := cl.Token()
	post := func(body string) *http.Request {
		r := cl.Request(http.MethodPost, "/in", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-TOKEN", token)
		return r
	}

	// The object, its "a" list and 10 numbers: 12 values.
	body := `{"a":[0,1,2,3,4,5,6,7,8,9]}`
	done := make(chan int, 1)
	go func() { done <- cl.Do(post(body)).Code }()
	deadline := time.Now().Add(5 * time.Second)
	want := int64(memory - len(body) - 12*1024)
	for {
		if m, _ := srv.Budgets(); m == want {
			break
		}
		if time.Now().After(deadline) {
			m, _ := srv.Budgets()
			t.Fatalf("budget free %d while the request runs, want %d", m, want)
		}
		time.Sleep(time.Millisecond)
	}
	close(gate)
	if code := <-done; code != 200 {
		t.Fatalf("status %d", code)
	}

	r := cl.Do(post(`{"a":[` + strings.Repeat("0,", 64) + `0]}`))
	r.Status(500)
	if r.Header.Get("Set-Cookie") != "" || r.Header.Get("X-Frame-Options") != "" {
		t.Errorf("headers %v", r.Header)
	}
	if m, s := srv.Budgets(); m != memory || s != 1<<16 {
		t.Errorf("budgets left at %d and %d", m, s)
	}
}

// TestBodyBudget_ParseReservation: a urlencoded or JSON body reserves its
// parse before it parses: twice its bytes for the string copy and the
// parsed strings, and for JSON 1 KiB per place a value can start (D71),
// so a long string reserves two values, not the whole budget. After the
// parse it holds its bytes and, for JSON, its counted values.
func TestBodyBudget_ParseReservation(t *testing.T) {
	const memory = 1 << 16
	long := strings.Repeat("x", 4000)
	for _, c := range []struct {
		name, contentType string
		body              func(token string) string
		values            int
	}{
		{"json", "application/json", func(string) string { return `{"a":"` + long + `"}` }, 2},
		{"form", "application/x-www-form-urlencoded", func(token string) string { return "_token=" + url.QueryEscape(token) + "&a=" + long }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t, smallLimits(1<<16, memory, 1<<16, 1<<16))
			var got validate.Input
			gate := make(chan struct{})
			srv := server(t, a, inputRow(&got, gate))
			var before []int64
			srv.SetBeforeBodyParse(func() {
				m, _ := srv.Budgets()
				before = append(before, m)
			})
			cl := testkit.NewClient(t, a, srv)
			token := cl.Token()
			body := c.body(token)
			r := cl.Request(http.MethodPost, "/in", strings.NewReader(body))
			r.Header.Set("Content-Type", c.contentType)
			r.Header.Set("X-CSRF-TOKEN", token)
			done := make(chan int, 1)
			go func() { done <- cl.Do(r).Code }()
			after := int64(memory - len(body) - c.values*1024)
			deadline := time.Now().Add(5 * time.Second)
			for m, _ := srv.Budgets(); m != after; m, _ = srv.Budgets() {
				if time.Now().After(deadline) {
					t.Fatalf("budget free %d while the handler runs, want %d", m, after)
				}
				time.Sleep(time.Millisecond)
			}
			close(gate)
			if code := <-done; code != 200 {
				t.Fatalf("status %d", code)
			}
			if want := int64(memory - 3*len(body) - c.values*1024); len(before) != 1 || before[0] != want {
				t.Errorf("budget free before the parse %v, want [%d]", before, want)
			}
			if v, _ := got.String("a"); len(v) != 4000 {
				t.Errorf("a has %d bytes", len(v))
			}
			if m, s := srv.Budgets(); m != memory || s != 1<<16 {
				t.Errorf("budgets left at %d and %d", m, s)
			}
		})
	}
}

// TestBodyBudget_JSONReservedBeforeParse (D71): a JSON body reserves the
// most its values could cost (1 KiB per place a value can start, at most the whole budget)
// before it parses, so a body waiting for budget has built no parsed tree;
// once granted it parses and gives back what its values do not cost. The
// login form, read before any session or gate, waits the same way.
func TestBodyBudget_JSONReservedBeforeParse(t *testing.T) {
	const memory = 1 << 16 // 64 values
	for _, c := range []struct{ name, path string }{
		{"a public row", "/in"},
		{"the login form", "/login"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := testkit.New(t, smallLimits(1<<16, memory, 1<<16, 1<<16))
			var got validate.Input
			gate := make(chan struct{})
			srv := server(t, a, inputRow(&got, gate))
			var parsed atomic.Int32
			srv.SetBeforeBodyParse(func() { parsed.Add(1) })
			cl := testkit.NewClient(t, a, srv)
			token := cl.Token()
			post := func(path, body string) *http.Request {
				r := cl.Request(http.MethodPost, path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-CSRF-TOKEN", token)
				return r
			}
			list := func(key string, n int) string {
				items := make([]string, n)
				for i := range items {
					items[i] = "0"
				}
				return `{"` + key + `":[` + strings.Join(items, ",") + `]}`
			}

			// The first holds its bytes and 42 values (the object, the list,
			// 40 numbers) inside its handler.
			first := list("a", 40)
			firstDone := make(chan int, 1)
			go func() { firstDone <- cl.Do(post("/in", first)).Code }()
			deadline := time.Now().Add(5 * time.Second)
			for m, _ := srv.Budgets(); m != int64(memory-len(first)-42*1024); m, _ = srv.Budgets() {
				if time.Now().After(deadline) {
					t.Fatalf("budget free %d while the first request runs", m)
				}
				time.Sleep(time.Millisecond)
			}

			// The second could cost more than is free, so it waits, unparsed.
			second := list("email", 30)
			secondDone := make(chan int, 1)
			go func() { secondDone <- cl.Do(post(c.path, second)).Code }()
			for srv.BudgetWaiters() != 1 {
				if time.Now().After(deadline) {
					t.Fatal("the second request never waited for budget")
				}
				time.Sleep(time.Millisecond)
			}
			if n := parsed.Load(); n != 1 {
				t.Fatalf("%d JSON bodies parsed while the second waits, want 1", n)
			}

			close(gate)
			if code := <-firstDone; code != 200 {
				t.Fatalf("first status %d", code)
			}
			if code := <-secondDone; code >= 500 {
				t.Fatalf("second status %d", code)
			}
			if n := parsed.Load(); n != 2 {
				t.Errorf("%d JSON bodies parsed, want 2", n)
			}
			if c.path == "/in" && !slices.Contains(got.Keys(), "email") {
				t.Errorf("second input %v", got.Keys())
			}
			if m, s := srv.Budgets(); m != memory || s != 1<<16 {
				t.Errorf("budgets left at %d and %d", m, s)
			}
		})
	}
}
