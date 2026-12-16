package harness

import (
	"bytes"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Client is one browser: its own cookie jar, and redirects are never
// followed silently, because where the app redirects to is part of what
// tests assert.
type Client struct {
	t       testing.TB
	inst    *Instance
	http    *http.Client
	shellOK bool
}

// Response is a fully read HTTP response.
type Response struct {
	Status int
	Header http.Header
	Body   string
	base   string
}

// File is one part of a multipart upload.
type File struct {
	Field, Name, ContentType string
	Data                     []byte
}

// NewClient returns a signed-out browser for this instance.
func (i *Instance) NewClient(t testing.TB) *Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &Client{t: t, inst: i, http: &http.Client{
		Jar:     jar,
		Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// shellRoutes queue a job that runs Composer or npm in the checkout
// (InstallScreenshotsJob, UninstallScreenshotsJob). With the sync queue the
// job would run inside the request and modify the checkout.
var shellRoutes = []string{"/settings/screenshots/install", "/settings/screenshots/uninstall"}

// toggleRoute is PATCH settings/screenshots: enabling it queues the install
// job too, but only when the queue is not sync, so it is safe on the default
// instance and refused on a database-queue one unless the test opts in.
const toggleRoute = "/settings/screenshots"

// AllowShellRoutes lets this client post to the routes that queue a job
// running Composer or npm. It is only safe when nothing runs the job: the
// instance must use the database queue (Options.Env QUEUE_CONNECTION), and no
// worker command is in the Command allowlist.
func (c *Client) AllowShellRoutes() {
	c.t.Helper()
	if c.inst.Target == TargetPHP && c.inst.env["QUEUE_CONNECTION"] != "database" {
		c.t.Fatal("AllowShellRoutes needs Options.Env QUEUE_CONNECTION=database, so the job is queued and never run")
	}
	c.shellOK = true
}

// routePath reduces a request path to what Laravel would route, so encoded,
// doubled or trailing slashes and a leading /index.php cannot slip past
// the refusal.
func routePath(p string) string {
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	p = strings.ToLower(path.Clean("/" + p))
	p = strings.TrimPrefix(p, "/index.php")
	if p == "" {
		p = "/"
	}
	return p
}

func (c *Client) refuse(req *http.Request) error {
	if c.shellOK {
		return nil
	}
	p := routePath(req.URL.Path)
	if slices.Contains(shellRoutes, p) {
		return fmt.Errorf("%s %s: this route runs Composer or npm in the checkout; see Client.AllowShellRoutes", req.Method, req.URL.Path)
	}
	if p == toggleRoute && c.inst.env["QUEUE_CONNECTION"] != "sync" && c.inst.Target == TargetPHP {
		return fmt.Errorf("%s %s: on a %s queue, enabling screenshots queues the install job; see Client.AllowShellRoutes",
			req.Method, req.URL.Path, c.inst.env["QUEUE_CONNECTION"])
	}
	return nil
}

// Location is the redirect target as a path, whether the app sent an
// absolute URL (Laravel does) or a relative one.
func (r *Response) Location() string {
	loc := r.Header.Get("Location")
	if loc == "" {
		return ""
	}
	if p, ok := localPath(loc, r.base); ok {
		return p
	}
	return loc // another site: keep it whole so the test sees it
}

// LocalPath turns a URL the app wrote (a mailed link, a link on a page)
// into the path and query to request from this instance. It accepts the
// instance's own origin and APP_URL / KLOG_URL, which has no port: PHP
// builds a mailed link from the request's host, port included, and Go
// from KLOG_URL (architecture 7), so the two targets' links differ in the
// port alone. Tests compare and follow such links by path and query only.
func (i *Instance) LocalPath(raw string) (string, error) {
	if p, ok := localPath(raw, i.BaseURL); ok {
		return p, nil
	}
	return "", fmt.Errorf("%q is not a URL of this app (%s or %s)", raw, i.BaseURL, appURL)
}

// GetURL requests a URL the app wrote, such as a mailed link, from this
// instance (see LocalPath).
func (c *Client) GetURL(raw string) *Response {
	c.t.Helper()
	p, err := c.inst.LocalPath(raw)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.Get(p)
}

// localPath is the path and query of raw when it is relative or points at
// base or at appURL.
func localPath(raw, base string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil {
		return "", false
	}
	if u.Scheme != "" || u.Host != "" {
		if origin := u.Scheme + "://" + u.Host; origin != base && origin != appURL {
			return "", false
		}
	}
	// Laravel redirects home as "http://host:port", with no path.
	p := u.EscapedPath()
	if p == "" {
		p = "/"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p, true
}

// Text is the body with tags removed and entities decoded, for copy
// assertions that should not depend on markup.
func (r *Response) Text() string { return htmlText(r.Body) }

// htmlText removes tags, scripts and styles, decodes entities and collapses
// whitespace.
func htmlText(s string) string {
	s = tagRE.ReplaceAllString(s, " ")
	return strings.Join(strings.Fields(html.UnescapeString(s)), " ")
}

var (
	tagRE   = regexp.MustCompile(`(?s)<(script|style)\b.*?</(script|style)>|<[^>]*>`)
	tokenRE = regexp.MustCompile(`name="_token"\s+value="([^"]+)"`)
)

// Get requests a path.
func (c *Client) Get(path string) *Response {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodGet, c.inst.BaseURL+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.Do(req)
}

// Follow requests the redirect target of r.
func (c *Client) Follow(r *Response) *Response {
	c.t.Helper()
	if r.Location() == "" {
		c.t.Fatalf("status %d has no Location to follow", r.Status)
	}
	return c.Get(r.Location())
}

// Token loads a page and returns the CSRF token of its first form. Some
// pages act on GET (the 2FA challenge mails a new code on every load), so
// load those once and keep the token.
func (c *Client) Token(page string) string {
	c.t.Helper()
	r := c.Get(page)
	return r.Token(c.t)
}

// Token returns the CSRF token of the first form on the page.
func (r *Response) Token(t testing.TB) string {
	t.Helper()
	m := tokenRE.FindStringSubmatch(r.Body)
	if m == nil {
		t.Fatalf("no _token field on the page (status %d)", r.Status)
	}
	return html.UnescapeString(m[1])
}

// Post submits a form exactly as given. No CSRF token is added.
func (c *Client) Post(path string, form url.Values) *Response {
	c.t.Helper()
	return c.post(path, "", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
}

// post sends a POST to action. A page sends its URL as Referer, which
// Laravel's back() prefers; Post sends none.
func (c *Client) post(action, referer, contentType string, body io.Reader) *Response {
	c.t.Helper()
	req, err := http.NewRequest(http.MethodPost, c.inst.BaseURL+action, body)
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	if referer != "" {
		req.Header.Set("Referer", c.inst.BaseURL+referer)
	}
	return c.Do(req)
}

// Submit loads page for its CSRF token, then posts the form to action as a
// browser without JavaScript does. A method other than POST is sent as the
// _method field.
func (c *Client) Submit(page, method, action string, form url.Values) *Response {
	c.t.Helper()
	form = cloneValues(form)
	form.Set("_token", c.Token(page))
	if method != http.MethodPost {
		form.Set("_method", method)
	}
	return c.post(action, page, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
}

// SubmitMultipart is Submit for forms with enctype multipart/form-data.
func (c *Client) SubmitMultipart(page, action string, form url.Values, files []File) *Response {
	c.t.Helper()
	form = cloneValues(form)
	form.Set("_token", c.Token(page))
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, name := range sortedKeys(form) {
		for _, v := range form[name] {
			if err := w.WriteField(name, v); err != nil {
				c.t.Fatal(err)
			}
		}
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, f.Field, f.Name))
		h.Set("Content-Type", f.ContentType)
		part, err := w.CreatePart(h)
		if err != nil {
			c.t.Fatal(err)
		}
		part.Write(f.Data)
	}
	if err := w.Close(); err != nil {
		c.t.Fatal(err)
	}
	return c.post(action, page, w.FormDataContentType(), &body)
}

// Login submits the login form.
func (c *Client) Login(email, password string) *Response {
	c.t.Helper()
	return c.Submit("/login", http.MethodPost, "/login", url.Values{"email": {email}, "password": {password}})
}

// Do sends a request built by the test. It refuses the routes that shell
// out, and fails the test if the server has exited, even when the request
// got an answer.
func (c *Client) Do(req *http.Request) *Response {
	c.t.Helper()
	if err := c.refuse(req); err != nil {
		c.t.Fatal(err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.inst.checkAlive(c.t)
		c.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("%s %s: reading body: %v", req.Method, req.URL.Path, err)
	}
	c.inst.checkAlive(c.t)
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: string(body), base: c.inst.BaseURL}
}

// Cookies are the cookies this browser holds for the instance. A test that
// sends a request with another Host header adds them itself: the client
// picks cookies by the Host header, as a browser on that host would.
func (c *Client) Cookies() []*http.Cookie {
	u, err := url.Parse(c.inst.BaseURL)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.http.Jar.Cookies(u)
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}
