package clippings_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// WebClippingContentService's tests. PHP's fake the HTTP client; here the
// real one runs against testkit's fake internet, over http since its server
// holds no certificate.

// publicAddr is an address netguard lets through.
const publicAddr = "93.184.215.14"

type site struct {
	app      *testkit.App
	internet *testkit.Internet
	fetcher  *clippings.Fetcher

	mu      sync.Mutex
	handler http.HandlerFunc
}

// newSite is an app whose internet serves example.com, and a name that
// resolves to a private address.
func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{}
	s.internet = testkit.NewInternet(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		h := s.handler
		s.mu.Unlock()
		h(w, r)
	}))
	s.internet.Set("example.com", publicAddr)
	s.internet.Set("internal.example", "10.0.0.1")
	s.app = testkit.New(t, testkit.WithInternet(s.internet))
	s.fetcher = &clippings.Fetcher{DB: s.app.Store, Net: s.app.Net, Now: s.app.Clock().Now, Log: s.app.Logger}
	return s
}

func (s *site) serve(h http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = h
}

func page(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

// text is what Text makes of url: "" for a title or content that PHP's
// extractText would leave null.
func (s *site) text(t *testing.T, url string) (title, content string) {
	t.Helper()
	title, html, ok, err := s.fetcher.Text(context.Background(), url)
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	if !ok && html.String() != "" {
		t.Errorf("%s: content %q though there is none to keep", url, html.String())
	}
	return title, html.String()
}

// extract serves body and returns what Text makes of it.
func (s *site) extract(t *testing.T, body string) (title, content string) {
	t.Helper()
	s.serve(page(body))
	return s.text(t, "http://example.com")
}

func wantContent(t *testing.T, s *site, body, want string) {
	t.Helper()
	if _, got := s.extract(t, body); got != want {
		t.Errorf("content %q, want %q", got, want)
	}
}

func wantContains(t *testing.T, content string, has, lacks []string) {
	t.Helper()
	for _, w := range has {
		if !strings.Contains(content, w) {
			t.Errorf("content %q lacks %q", content, w)
		}
	}
	for _, w := range lacks {
		if strings.Contains(content, w) {
			t.Errorf("content %q has %q", content, w)
		}
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_ExtractsTitleAndContentFromASimplePage(t *testing.T) {
	s := newSite(t)
	title, content := s.extract(t, "<html><head><title>Test Page</title></head><body><p>Hello world</p></body></html>")
	if title != "Test Page" || content != "<p>Hello world</p>" {
		t.Errorf("%q %q", title, content)
	}
	r := s.internet.Requests()
	if len(r) != 1 || r[0].Method != "GET" || r[0].Header.Get("User-Agent") != "Klog/1.0 (personal archiver)" {
		t.Errorf("sent %v", r)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_FetchesNothingFromAPrivateAddress(t *testing.T) {
	s := newSite(t)
	s.serve(page("<p>secret</p>"))
	for name, url := range map[string]string{
		"loopback":       "http://127.0.0.1:8080/admin",
		"cloud metadata": "http://169.254.169.254/latest/meta-data/",
		"a name that resolves to a private address": "https://internal.example/",
	} {
		if title, content := s.text(t, url); title != "" || content != "" {
			t.Errorf("%s: %q %q", name, title, content)
		}
	}
	if d := s.internet.Dialed(); len(d) != 0 {
		t.Errorf("dialed %v", d)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_StopsAtARedirectToAPrivateAddress(t *testing.T) {
	s := newSite(t)
	s.serve(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" {
			_, _ = io.WriteString(w, "<html><body><p>secret</p></body></html>")
			return
		}
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	})
	if title, content := s.text(t, "http://example.com/go"); title != "" || content != "" {
		t.Errorf("%q %q", title, content)
	}
	if n, d := len(s.internet.Requests()), s.internet.Dialed(); n != 1 || len(d) != 1 {
		t.Errorf("%d requests, dialed %v", n, d)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_FollowsARedirectToAnotherPublicPage(t *testing.T) {
	s := newSite(t)
	s.serve(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old":
			w.Header().Set("Location", "/new")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/new":
			_, _ = io.WriteString(w, "<html><head><title>Moved</title></head><body><p>Here now</p></body></html>")
		}
	})
	if title, content := s.text(t, "http://example.com/old"); title != "Moved" || content != "<p>Here now</p>" {
		t.Errorf("%q %q", title, content)
	}
	r := s.internet.Requests()
	if len(r) != 2 || r[1].Host != "example.com" || r[1].URI != "/new" {
		t.Errorf("sent %v", r)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_ReturnsNullForFailedHTTPRequests(t *testing.T) {
	s := newSite(t)
	s.serve(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "<title>Not Found</title><p>Not Found</p>")
	})
	if title, content := s.text(t, "http://example.com/missing"); title != "" || content != "" {
		t.Errorf("%q %q", title, content)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_ReturnsNullContentForEmptyPages(t *testing.T) {
	title, content := newSite(t).extract(t, "<html><head><title>Empty</title></head><body></body></html>")
	if title != "Empty" || content != "" {
		t.Errorf("%q %q", title, content)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_ReturnsNullTitleWhenNoTitleTagExists(t *testing.T) {
	title, content := newSite(t).extract(t, "<html><body><p>Content</p></body></html>")
	if title != "" || content != "<p>Content</p>" {
		t.Errorf("%q %q", title, content)
	}
}

func TestWebClippingContentService_WebClippingContentService_ExtractText_DecodesHTMLEntitiesInTitle(t *testing.T) {
	title, _ := newSite(t).extract(t, "<html><head><title>Tom &amp; Jerry &mdash; Classic</title></head><body><p>Content</p></body></html>")
	if title != "Tom & Jerry \u2014 Classic" {
		t.Errorf("title %q", title)
	}
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsScriptAndStyleElementsWithTheirContents(t *testing.T) {
	wantContent(t, newSite(t), "<body><script>alert(1)</script><style>.x{color:red}</style><p>Content</p></body>", "<p>Content</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsNavHeaderFooterAndAsideElements(t *testing.T) {
	s := newSite(t)
	_, content := s.extract(t, "<body><nav>Menu</nav><header>Top</header><p>Article</p><footer>Bottom</footer><aside>Sidebar</aside></body>")
	if content != "<p>Article</p>" {
		t.Errorf("content %q", content)
	}
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsFormButtonAndMenuElements(t *testing.T) {
	wantContent(t, newSite(t), "<body><p>Content</p><form><input></form><button>Click</button><menu>Nav</menu></body>", "<p>Content</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_PreservesHeadingTags(t *testing.T) {
	_, content := newSite(t).extract(t, "<body><h1>Title</h1><h2>Subtitle</h2><p>Text</p></body>")
	wantContains(t, content, []string{"<h1>Title</h1>", "<h2>Subtitle</h2>", "<p>Text</p>"}, nil)
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_PreservesListTags(t *testing.T) {
	_, content := newSite(t).extract(t, "<body><ul><li>One</li><li>Two</li></ul><ol><li>First</li></ol></body>")
	wantContains(t, content, []string{"<ul>", "<li>One</li>", "<ol>"}, nil)
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_PreservesBlockquoteTags(t *testing.T) {
	_, content := newSite(t).extract(t, "<body><blockquote>A wise quote</blockquote></body>")
	wantContains(t, content, []string{"<blockquote>A wise quote</blockquote>"}, nil)
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsAttributesFromPreservedTags(t *testing.T) {
	_, content := newSite(t).extract(t, `<body><p class="intro" id="main" style="color:red">Text</p><h1 data-id="5">Title</h1></body>`)
	wantContains(t, content, []string{"<p>Text</p>", "<h1>Title</h1>"}, []string{"class", "style", "data-id"})
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsNonStructuralTagsButKeepsTheirText(t *testing.T) {
	_, content := newSite(t).extract(t, `<body><p><strong>Bold</strong> and <span class="x">span text</span></p></body>`)
	wantContains(t, content, []string{"Bold", "span text"}, []string{"<strong>", "<span"})
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_DecodesHTMLEntitiesInContent(t *testing.T) {
	_, content := newSite(t).extract(t, "<body><p>Tom &amp; Jerry &mdash; classic</p></body>")
	wantContains(t, content, []string{"Tom & Jerry \u2014 classic"}, nil)
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_CollapsesExcessiveWhitespace(t *testing.T) {
	wantContent(t, newSite(t), "<body><p>Hello     world</p></body>", "<p>Hello world</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_RemovesEmptyTags(t *testing.T) {
	wantContent(t, newSite(t), "<body><p></p><p>Real content</p><div></div></body>", "<p>Real content</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_ProcessesDocumentsWithoutABodyTag(t *testing.T) {
	wantContent(t, newSite(t), "<p>Loose content</p>", "<p>Loose content</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsIframeAndSvgElements(t *testing.T) {
	wantContent(t, newSite(t), `<body><p>Content</p><iframe src="x"></iframe><svg><circle/></svg></body>`, "<p>Content</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsNoscriptElements(t *testing.T) {
	wantContent(t, newSite(t), "<body><noscript>Enable JS</noscript><p>Content</p></body>", "<p>Content</p>")
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsEncodedScriptTagsAfterEntityDecoding(t *testing.T) {
	_, content := newSite(t).extract(t, "<body><p>&lt;script&gt;alert(1)&lt;/script&gt;</p></body>")
	wantContains(t, content, []string{"alert(1)"}, []string{"<script>"})
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsEncodedImgTagsWithEventHandlersAfterEntityDecoding(t *testing.T) {
	_, content := newSite(t).extract(t, "<body><p>Safe text &lt;img src=x onerror=alert(1)&gt;</p></body>")
	wantContains(t, content, []string{"Safe text"}, []string{"<img", "onerror"})
}

func TestWebClippingContentService_WebClippingContentService_ContentExtraction_StripsAttributesFromEncodedAllowedTagsAfterEntityDecoding(t *testing.T) {
	s := newSite(t)
	for _, c := range []struct{ name, body, want string }{
		{"named entities", "&lt;p onclick=alert(1)&gt;Text&lt;/p&gt;", "<p>Text</p>"},
		{"numeric entities", "&#60;h1 onfocus=alert(1) autofocus tabindex=0&#62;Text&#x3c;/h1&#x3e;", "<h1>Text</h1>"},
		{"uppercase tag", "&lt;P ONCLICK=alert(1)&gt;Text&lt;/P&gt;", "<P>Text</P>"},
		{"newline before the attribute", "&lt;p\nonclick=alert(1)&gt;Text&lt;/p&gt;", "<p>Text</p>"},
		{"quoted closing bracket", `&lt;p title="&gt;" onclick=alert(1)&gt;Text&lt;/p&gt;`, "<p>Text</p>"},
		{"slash before the attribute", "&lt;p/onclick=alert(1)&gt;Text&lt;/p&gt;", "Text</p>"},
	} {
		if _, got := s.extract(t, "<body>"+c.body+"</body>"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// Any "<" that starts a tag must be a bare allowed tag. A "<" before a space
// or a digit is text, which strip_tags leaves alone on purpose. PHP's pattern
// says it with a lookahead, which RE2 lacks.
var bareTag = regexp.MustCompile(`(?i)^</?(?:h[1-6]|p|ul|ol|li|br|blockquote)\s*/?>`)

func safeOutput(content string) bool {
	for i := 0; i < len(content); i++ {
		if content[i] != '<' || i+1 == len(content) {
			continue
		}
		next := content[i+1] | 0x20
		if (next >= 'a' && next <= 'z' || strings.IndexByte("/!?", content[i+1]) >= 0) && !bareTag.MatchString(content[i:]) {
			return false
		}
	}
	return true
}

func TestWebClippingContentService_WebClippingContentService_OutputContract_OnlyEverOutputsAllowedTagsWithNoAttributes(t *testing.T) {
	if safeOutput("<p onclick=x>") || safeOutput("a</script>") || !safeOutput("<p>5 < 6</p>") {
		t.Fatal("safeOutput does not tell safe from unsafe")
	}
	s := newSite(t)
	for name, body := range map[string]string{
		"event handler on an allowed tag": `<p onclick="alert(1)">Text</p>`,
		"encoded event handler":           "&lt;p onclick=alert(1)&gt;Text&lt;/p&gt;",
		"double-encoded tag":              "&amp;lt;p onclick=alert(1)&amp;gt;Text",
		"numeric entities":                "&#60;h2 onmouseover=alert(1)&#62;Text&#60;/h2&#62;",
		"hex entities":                    "&#x3c;li style=x&#x3e;Text",
		"encoded script":                  "&lt;script&gt;alert(1)&lt;/script&gt;",
		"encoded image":                   "&lt;img src=x onerror=alert(1)&gt;",
		"encoded svg":                     "&lt;svg onload=alert(1)&gt;",
		"encoded iframe":                  "&lt;iframe src=javascript:alert(1)&gt;&lt;/iframe&gt;",
		"encoded link":                    `&lt;a href="javascript:alert(1)"&gt;x&lt;/a&gt;`,
		"quoted closing bracket":          `<p title=">" onclick=alert(1)>Text</p>`,
		"slash separator":                 "<p/onclick=alert(1)>Text</p>",
		"tab separator":                   "<p\tonclick=alert(1)>Text</p>",
		"unclosed tag":                    "<p onclick=alert(1) Text",
		"nested brackets":                 "<<p>p onclick=alert(1)>Text",
		"mixed case":                      "<BlockQuote OnClick=alert(1)>Text</BlockQuote>",
		"comment":                         "<!-- <p onclick=alert(1)> -->Text",
		"text with comparisons":           "<p>5 < 6 and 7 > 2</p>",
	} {
		if _, got := s.extract(t, "<body>"+body+"</body>"); !safeOutput(got) {
			t.Errorf("%s: unsafe output %q", name, got)
		}
	}
}

// A run over the database. quiet is Progress that records what it is told.
type told struct {
	found int
	items []string
	errs  []error
}

func (r *told) progress() clippings.Progress {
	return clippings.Progress{
		Found: func(n int) error { r.found = n; return nil },
		Item: func(url string, o clippings.Outcome, err error) error {
			r.items = append(r.items, url+" "+[]string{"fetched", "no content", "failed"}[o])
			r.errs = append(r.errs, err)
			return nil
		},
	}
}

func (s *site) clipping(t *testing.T, url string) int64 {
	t.Helper()
	return s.app.CreateClipping(t, s.app.CreateMemory(t).ID, url).ID
}

func (s *site) row(t *testing.T, id int64) store.WebClipping {
	t.Helper()
	c, ok, err := store.WebClippingByIDWithTrashed(context.Background(), s.app.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("clipping %d: %v (found %v)", id, err, ok)
	}
	return c
}

// A fetch that fails is logged with the clipping and its cause, and the run
// goes on; an empty title is stored as NULL.
func TestFetch_ReadFailureLogsMessageAndError(t *testing.T) {
	s := newSite(t)
	s.internet.Set("down.example", "93.184.215.15")
	s.internet.Down("93.184.215.15")
	s.serve(page("<p>Text</p>"))
	bad := s.clipping(t, "http://down.example/")
	good := s.clipping(t, "http://example.com/")
	var r told
	res, err := s.fetcher.Run(context.Background(), 0, r.progress())
	if err != nil || res != (clippings.Result{Total: 2, Fetched: 1, Remaining: 1}) || r.found != 2 {
		t.Fatalf("%+v, found %d, %v", res, r.found, err)
	}
	if want := []string{"http://down.example/ failed", "http://example.com/ fetched"}; !slices.Equal(r.items, want) {
		t.Errorf("items %q", r.items)
	}
	if r.errs[0] == nil || r.errs[1] != nil {
		t.Errorf("errors %v", r.errs)
	}
	logs := s.app.Logs()
	wantContains(t, logs, []string{
		`"level":"ERROR"`, `"msg":"Content fetch failed for WebClipping #1"`, `"url":"http://down.example/"`, `"error":"`,
	}, nil)
	if c := s.row(t, bad); c.FetchAttempts != 1 || c.Content.Valid {
		t.Errorf("failed row %+v", c)
	}
	if c := s.row(t, good); c.FetchAttempts != 1 || c.Content != store.NewText("<p>Text</p>") || c.Title.Valid {
		t.Errorf("fetched row %+v", c)
	}
}

func TestFetch_AttemptsCountedBeforeTheTry(t *testing.T) {
	s := newSite(t)
	id := s.clipping(t, "http://example.com/")
	var during int64
	s.serve(func(http.ResponseWriter, *http.Request) {
		var n int64
		if err := s.app.Store.Read().QueryRowContext(context.Background(),
			"SELECT fetch_attempts FROM web_clippings WHERE id = ?", id).Scan(&n); err != nil {
			n = -1
		}
		s.mu.Lock()
		during = n
		s.mu.Unlock()
	})
	var r told
	if _, err := s.fetcher.Run(context.Background(), 0, r.progress()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if during != 1 {
		t.Errorf("attempts %d while the page was fetched, want 1", during)
	}
}

// A canceled run stops without calling what it interrupted a failure.
func TestFetch_CanceledRunLogsNothing(t *testing.T) {
	s := newSite(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.serve(func(_ http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	first := s.clipping(t, "http://example.com/1")
	second := s.clipping(t, "http://example.com/2")
	var r told
	_, err := s.fetcher.Run(ctx, 0, r.progress())
	if !errors.Is(err, context.Canceled) || len(r.items) != 0 {
		t.Errorf("err %v, items %q", err, r.items)
	}
	if strings.Contains(s.app.Logs(), `"level":"ERROR"`) {
		t.Errorf("logged: %s", s.app.Logs())
	}
	if a, b := s.row(t, first).FetchAttempts, s.row(t, second).FetchAttempts; a != 1 || b != 0 {
		t.Errorf("attempts %d and %d, want 1 and 0", a, b)
	}
}

// limits records the deadlines a fetch's lookup and connection are given.
type limits struct{ lookup, connect time.Duration }

func (l *limits) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	deadline, _ := ctx.Deadline()
	l.lookup = time.Until(deadline)
	return []netip.Addr{netip.MustParseAddr(publicAddr)}, nil
}

func (l *limits) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	deadline, _ := ctx.Deadline()
	l.connect = time.Until(deadline)
	return nil, errors.New("unreachable")
}

// A page that hangs must not hang the nightly run: 15 seconds a hop, 10 to
// connect.
func TestFetch_Timeouts(t *testing.T) {
	l := &limits{}
	f := &clippings.Fetcher{Net: netguard.NewClient(netguard.Config{Resolver: l, Dial: l.dial})}
	if _, _, _, err := f.Text(context.Background(), "http://example.com/"); err == nil {
		t.Fatal("want the dial's error")
	}
	if l.lookup > 15*time.Second || l.lookup < 14*time.Second || l.connect > 10*time.Second || l.connect < 9*time.Second {
		t.Errorf("limits %s and %s, want 15s and 10s", l.lookup, l.connect)
	}
}

// A 3xx that names nowhere to go is not a page, as PHP's successful() has it.
func TestFetch_RedirectWithoutLocationHasNoContent(t *testing.T) {
	s := newSite(t)
	s.serve(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "<body><p>Moved</p></body>")
	})
	if title, content := s.text(t, "http://example.com/"); title != "" || content != "" {
		t.Errorf("kept %q, %q", title, content)
	}
}
