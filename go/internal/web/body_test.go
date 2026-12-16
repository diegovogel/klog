package web_test

import (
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
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/config"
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
	root := filepath.Join(a.Config.DataDir, "tmp", "http")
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
		left, _ := filepath.Glob(filepath.Join(a.Config.DataDir, "tmp", "http", "*", "*"))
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
