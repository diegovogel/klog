package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/web"
	"github.com/diegovogel/klog/internal/web/assets"
	"github.com/diegovogel/klog/internal/web/public"
	"github.com/diegovogel/klog/internal/web/templates"
)

// Deps builds what web.New needs from the app, as cli serve does, with the
// test clock and random source.
func (a *App) Deps(t testing.TB) web.Deps {
	t.Helper()
	return web.Deps{
		Config:    a.Config,
		DB:        a.Store,
		Now:       a.clock.Now,
		Rand:      a.Rand,
		Logger:    a.Logger,
		Data:      a.Data,
		SpoolDir:  a.SpoolDir(),
		Media:     a.Media,
		Removals:  a.Removals,
		Uploads:   a.App.Uploads,
		JobsWake:  a.WakeJobs,
		Sessions:  a.App.Sessions,
		Demo:      a.Demo,
		Templates: templates.FS,
		Assets:    assets.FS,
		Public:    public.FS,
		ModTime:   Start,
		Auth:      a.App.Auth,
	}
}

// Sessions is the app's session store.
func (a *App) Sessions() *session.Store { return a.App.Sessions }

// Client is a browser for the app's web.Server (13.2): it keeps cookies,
// sends the Host header "localhost" and the client address 192.0.2.1.
func (a *App) Client(t testing.TB) *Client {
	t.Helper()
	srv, err := web.New(a.Deps(t))
	if err != nil {
		t.Fatalf("testkit: web.New: %v", err)
	}
	return NewClient(t, a, srv)
}

// NewClient is a Client for any handler over the app, such as a server
// with test-only rows.
func NewClient(t testing.TB, a *App, h http.Handler) *Client {
	return &Client{
		t: t, a: a, h: h, sessions: a.Sessions(),
		Host: "localhost", RemoteAddr: "192.0.2.1:4321", Header: http.Header{},
	}
}

// Client sends requests to a handler in process.
type Client struct {
	t        testing.TB
	a        *App
	h        http.Handler
	sessions *session.Store
	mu       sync.Mutex // cookies; a Client may send requests concurrently
	cookies  []*http.Cookie

	// Host is the Host header; RemoteAddr the peer address.
	Host, RemoteAddr string
	// Header is sent with every request.
	Header http.Header
}

// Part is one part of a multipart body; a Filename makes it a file part.
type Part struct {
	Name, Filename, ContentType string
	Body                        []byte
}

// Request builds a request to path with the client's headers and cookies.
func (c *Client) Request(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, "http://localhost"+path, body)
	r.Host = c.Host
	r.RemoteAddr = c.RemoteAddr
	for k, v := range c.Header {
		r.Header[k] = slices.Clone(v)
	}
	c.mu.Lock()
	for _, ck := range c.cookies {
		r.AddCookie(&http.Cookie{Name: ck.Name, Value: ck.Value})
	}
	c.mu.Unlock()
	return r
}

// Do sends r and keeps the cookies the response sets.
func (c *Client) Do(r *http.Request) *Response {
	c.t.Helper()
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	res := w.Result()
	for _, ck := range res.Cookies() {
		c.setCookie(ck)
	}
	body, _ := io.ReadAll(res.Body)
	return &Response{Code: res.StatusCode, Header: res.Header, Body: body, t: c.t, c: c}
}

func (c *Client) setCookie(ck *http.Cookie) {
	kept := ck.MaxAge >= 0 && ck.Value != ""
	if kept && scannedCookies[ck.Name] {
		c.a.Sensitive(ck.Value)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cookies = slices.DeleteFunc(c.cookies, func(x *http.Cookie) bool { return x.Name == ck.Name })
	if kept {
		c.cookies = append(c.cookies, ck)
	}
}

// scannedCookies are the cookies whose values the log scan looks for.
var scannedCookies = map[string]bool{session.CookieName: true, auth.RememberCookie: true, auth.DeviceCookie: true}

// Cookie is the value of a cookie the client holds.
func (c *Client) Cookie(name string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, ck := range c.cookies {
		if ck.Name == name {
			return ck.Value, true
		}
	}
	return "", false
}

// Get sends a GET; header is pairs of name and value.
func (c *Client) Get(path string, header ...string) *Response {
	c.t.Helper()
	r := c.Request(http.MethodGet, path, nil)
	setPairs(r, header)
	return c.Do(r)
}

// Post sends a urlencoded POST with the session's CSRF token added unless
// form has a _token key.
func (c *Client) Post(path string, form url.Values, header ...string) *Response {
	c.t.Helper()
	return c.send(http.MethodPost, path, form, header)
}

// Patch sends a PATCH as a browser form does: a POST with _method.
func (c *Client) Patch(path string, form url.Values, header ...string) *Response {
	c.t.Helper()
	return c.send(http.MethodPost, path, withMethod(form, http.MethodPatch), header)
}

// Delete sends a DELETE as a browser form does: a POST with _method.
func (c *Client) Delete(path string, form url.Values, header ...string) *Response {
	c.t.Helper()
	return c.send(http.MethodPost, path, withMethod(form, http.MethodDelete), header)
}

func withMethod(form url.Values, method string) url.Values {
	out := url.Values{}
	for k, v := range form {
		out[k] = v
	}
	out.Set("_method", method)
	return out
}

func (c *Client) send(method, path string, form url.Values, header []string) *Response {
	c.t.Helper()
	if _, ok := form["_token"]; !ok {
		with := url.Values{"_token": {c.Token()}}
		for k, v := range form {
			with[k] = v
		}
		form = with
	}
	r := c.Request(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	setPairs(r, header)
	return c.Do(r)
}

// PostJSON sends a JSON POST as the app's fetch helper does: the token in
// X-CSRF-TOKEN, Accept application/json and X-Requested-With.
func (c *Client) PostJSON(path string, body any, header ...string) *Response {
	c.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.t.Fatalf("testkit: %v", err)
	}
	token := c.Token()
	r := c.Request(http.MethodPost, path, bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	r.Header.Set("X-Requested-With", "XMLHttpRequest")
	r.Header.Set("X-CSRF-TOKEN", token)
	setPairs(r, header)
	return c.Do(r)
}

// PostMultipart sends a multipart POST with the parts in order; the CSRF
// token goes first unless a part is named _token.
func (c *Client) PostMultipart(path string, parts ...Part) *Response {
	c.t.Helper()
	if !slices.ContainsFunc(parts, func(p Part) bool { return p.Name == "_token" }) {
		parts = append([]Part{{Name: "_token", Body: []byte(c.Token())}}, parts...)
	}
	body, ct := Multipart(parts...)
	r := c.Request(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Content-Type", ct)
	return c.Do(r)
}

// PostChunk sends one chunk of a chunked upload as the upload script does:
// a multipart body with the chunk file (chunk.bin) and chunk_index, the
// token in X-CSRF-TOKEN, Accept application/json and X-Requested-With.
func (c *Client) PostChunk(path, index string, chunk []byte, header ...string) *Response {
	c.t.Helper()
	body, ct := Multipart(
		Part{Name: "chunk", Filename: "chunk.bin", ContentType: "application/octet-stream", Body: chunk},
		Part{Name: "chunk_index", Body: []byte(index)},
	)
	token := c.Token()
	r := c.Request(http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Content-Type", ct)
	fetchHeaders(r, token)
	setPairs(r, header)
	return c.Do(r)
}

// DeleteJSON sends a DELETE with no body as the app's fetch helper does.
func (c *Client) DeleteJSON(path string, header ...string) *Response {
	c.t.Helper()
	token := c.Token()
	r := c.Request(http.MethodDelete, path, nil)
	fetchHeaders(r, token)
	setPairs(r, header)
	return c.Do(r)
}

// fetchHeaders sets the headers resources/js/lib/http.js sends. The
// token is read before the request is built, since reading it may start
// the client's session.
func fetchHeaders(r *http.Request, token string) {
	r.Header.Set("Accept", "application/json, text/plain, */*")
	r.Header.Set("X-Requested-With", "XMLHttpRequest")
	r.Header.Set("X-CSRF-TOKEN", token)
}

// Multipart encodes parts as a multipart/form-data body and its
// Content-Type.
func Multipart(parts ...Part) ([]byte, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for _, p := range parts {
		h := textproto.MIMEHeader{}
		if p.Filename != "" {
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, p.Name, p.Filename))
			ct := p.ContentType
			if ct == "" {
				ct = "application/octet-stream"
			}
			h.Set("Content-Type", ct)
		} else {
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q`, p.Name))
		}
		w, _ := mw.CreatePart(h)
		_, _ = w.Write(p.Body)
	}
	_ = mw.Close()
	return b.Bytes(), mw.FormDataContentType()
}

func setPairs(r *http.Request, pairs []string) {
	for i := 0; i+1 < len(pairs); i += 2 {
		r.Header.Set(pairs[i], pairs[i+1])
	}
}

// Session is the client's current session, read without changing it. A
// client without a session cookie gets one first through HEAD /offline,
// which stores no previous URL.
func (c *Client) Session() *session.Session {
	c.t.Helper()
	if _, ok := c.Cookie(session.CookieName); !ok {
		c.Do(c.Request(http.MethodHead, "/offline", nil))
	}
	sess, err := c.sessions.Load(context.Background(), c.Request(http.MethodGet, "/", nil))
	if err != nil {
		c.t.Fatalf("testkit: loading the session: %v", err)
	}
	return sess
}

// Token is the session's CSRF token.
func (c *Client) Token() string {
	c.t.Helper()
	token := c.Session().Token()
	c.a.Sensitive(token)
	return token
}

// Acting changes how ActingAs signs a client in.
type Acting func(*acting)

type acting struct {
	epoch        int64
	twoFactorDue bool
}

// AuthEpoch stores n as the session's auth epoch instead of the row's.
func AuthEpoch(n int64) Acting { return func(a *acting) { a.epoch = n } }

// PendingTwoFactor leaves the session at the two-factor challenge.
func PendingTwoFactor() Acting { return func(a *acting) { a.twoFactorDue = true } }

// ActingAs signs the client in as u, as session.Store.Login does at the end
// of a login, with two-factor passed. The session's epoch is the users
// row's session_epoch as stored now (u's own when the row is gone), so a
// revocation the test made after reading u still counts.
func (c *Client) ActingAs(u store.User, opts ...Acting) *Client {
	c.t.Helper()
	o := acting{epoch: u.SessionEpoch}
	if row, ok, err := store.UserByID(context.Background(), c.a.Store.Read(), u.ID); err != nil {
		c.t.Fatalf("testkit: ActingAs: %v", err)
	} else if ok {
		o.epoch = row.SessionEpoch
	}
	for _, opt := range opts {
		opt(&o)
	}
	sess := c.Session()
	err := c.a.Store.Write(context.Background(), func(tx *store.Tx) error {
		return c.sessions.Login(tx, sess, u.ID, o.epoch)
	})
	if err != nil {
		c.t.Fatalf("testkit: ActingAs: %v", err)
	}
	sess.TwoFactorOK = !o.twoFactorDue
	w := httptest.NewRecorder()
	if err := c.sessions.Commit(context.Background(), w, sess, false); err != nil {
		c.t.Fatalf("testkit: ActingAs: %v", err)
	}
	for _, ck := range w.Result().Cookies() {
		c.setCookie(ck)
	}
	return c
}

// SetCookie gives the client a cookie, as if a response had set it (a
// remember cookie made with auth.Service.RememberValue). An empty value
// drops the cookie; to send an empty value, add the header to a Request.
func (c *Client) SetCookie(name, value string) {
	c.setCookie(&http.Cookie{Name: name, Value: value})
}

// Response is what the handler answered.
type Response struct {
	Code   int
	Header http.Header
	Body   []byte
	t      testing.TB
	c      *Client
}

// Text is the body as a string.
func (r *Response) Text() string { return string(r.Body) }

// Cookie is the last Set-Cookie the response sent for name, with its
// attributes; a forgotten cookie has MaxAge < 0 (Max-Age=0).
func (r *Response) Cookie(name string) (*http.Cookie, bool) {
	var found *http.Cookie
	for _, ck := range (&http.Response{Header: r.Header}).Cookies() {
		if ck.Name == name {
			found = ck
		}
	}
	return found, found != nil
}

// Status fails the test unless the status is code.
func (r *Response) Status(code int) *Response {
	r.t.Helper()
	if r.Code != code {
		r.t.Errorf("status %d, want %d; body: %.400s", r.Code, code, r.Body)
	}
	return r
}

// RedirectsTo fails the test unless the response is a 302 to path.
func (r *Response) RedirectsTo(path string) *Response {
	r.t.Helper()
	if r.Code != http.StatusFound || r.Header.Get("Location") != path {
		r.t.Errorf("got %d to %q, want 302 to %q", r.Code, r.Header.Get("Location"), path)
	}
	return r
}

// Contains fails the test unless the body contains s.
func (r *Response) Contains(s string) *Response {
	r.t.Helper()
	if !bytes.Contains(r.Body, []byte(s)) {
		r.t.Errorf("body lacks %q: %.600s", s, r.Body)
	}
	return r
}

// JSON decodes the body into v.
func (r *Response) JSON(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		r.t.Fatalf("decoding %q: %v", r.Body, err)
	}
}

// SessionHasErrors fails the test unless the session's bag has an error
// for each key.
func (r *Response) SessionHasErrors(bag string, keys ...string) *Response {
	r.t.Helper()
	errs := r.c.Session().Errors(bag)
	for _, k := range keys {
		if !errs.Has(k) {
			r.t.Errorf("session bag %q lacks an error for %q (has %v)", bag, k, errs.Keys())
		}
	}
	return r
}

// SessionHasNoErrors fails the test when the session has any error in bag.
func (r *Response) SessionHasNoErrors(bag string) *Response {
	r.t.Helper()
	if errs := r.c.Session().Errors(bag); !errs.Empty() {
		r.t.Errorf("session bag %q has errors %v", bag, errs.All())
	}
	return r
}
