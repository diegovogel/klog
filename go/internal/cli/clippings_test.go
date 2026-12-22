package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// klog clippings fetch-content (FetchClippingContent.php). PHP's tests stand
// a mock in for the content service; here the command fetches from testkit's
// fake internet, where example.com answers with a page.

const publicAddr = "93.184.215.14"

func fetchApp(t *testing.T, handler http.HandlerFunc) (*testkit.App, *testkit.Internet, int64) {
	t.Helper()
	if handler == nil {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "<title>Test Page</title><body><p>Extracted text</p></body>")
		}
	}
	internet := testkit.NewInternet(t, handler)
	internet.Set("example.com", publicAddr)
	a := testkit.New(t, testkit.WithInternet(internet))
	return a, internet, a.CreateMemory(t).ID
}

// fetchRun runs the command on a's app, as `klog clippings fetch-content`
// with args does.
func fetchRun(t *testing.T, a *testkit.App, args ...string) string {
	t.Helper()
	limit, err := parseFetchLimit(args)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	var out bytes.Buffer
	if err := fetchContent(context.Background(), a.App, IO{In: strings.NewReader(""), Out: &out}, limit); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

func wantLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(out, l+"\n") {
			t.Errorf("output lacks %q:\n%s", l, out)
		}
	}
}

func clippingRow(t *testing.T, a *testkit.App, id int64) store.WebClipping {
	t.Helper()
	c, ok, err := store.WebClippingByIDWithTrashed(context.Background(), a.Store.Read(), id)
	if err != nil || !ok {
		t.Fatalf("clipping %d: %v (found %v)", id, err, ok)
	}
	return c
}

func wantNoErrorLog(t *testing.T, a *testkit.App) {
	t.Helper()
	if strings.Contains(a.Logs(), `"level":"ERROR"`) {
		t.Errorf("logged an error:\n%s", a.Logs())
	}
}

func TestFetchClippingContent_ClippingsFetchContent_ReportsWhenAllClippingsAlreadyHaveContent(t *testing.T) {
	a, internet, memory := fetchApp(t, nil)
	a.CreateClipping(t, memory, "http://example.com/", testkit.ClippingContent("<p>Had</p>"))
	if out := fetchRun(t, a); out != "All web clippings already have content.\n" {
		t.Errorf("output %q", out)
	}
	if len(internet.Dialed()) != 0 {
		t.Errorf("dialed %v", internet.Dialed())
	}
}

func TestFetchClippingContent_ClippingsFetchContent_FetchesNothingForAClippingOnAPrivateAddressAndLogsNoError(t *testing.T) {
	a, internet, memory := fetchApp(t, nil)
	c := a.CreateClipping(t, memory, "http://169.254.169.254/latest/meta-data/")
	wantLines(t, fetchRun(t, a, "--limit=0"), "  No content: http://169.254.169.254/latest/meta-data/")
	if len(internet.Dialed()) != 0 {
		t.Errorf("dialed %v", internet.Dialed())
	}
	wantNoErrorLog(t, a)
	if got := clippingRow(t, a, c.ID); got.Content.Valid || got.FetchAttempts != 1 {
		t.Errorf("row %+v", got)
	}
}

func TestFetchClippingContent_ClippingsFetchContent_FetchesContentForClippingsWithoutIt(t *testing.T) {
	a, _, memory := fetchApp(t, nil)
	first := a.CreateClipping(t, memory, "http://example.com/1")
	second := a.CreateClipping(t, memory, "http://example.com/2")
	out := fetchRun(t, a, "--limit=0")
	want := "Found 2 web clipping(s) to fetch.\n  Fetched: http://example.com/1\n  Fetched: http://example.com/2\nFetched 2/2 clippings. 0 failed.\n"
	if out != want {
		t.Errorf("output %q", out)
	}
	for _, id := range []int64{first.ID, second.ID} {
		if c := clippingRow(t, a, id); c.Content != store.NewText("<p>Extracted text</p>") || c.Title != store.NewText("Test Page") {
			t.Errorf("row %+v", c)
		}
	}
}

func TestFetchClippingContent_ClippingsFetchContent_SkipsClippingsThatAlreadyHaveContent(t *testing.T) {
	a, internet, memory := fetchApp(t, nil)
	done := a.CreateClipping(t, memory, "http://example.com/done", testkit.ClippingContent("<p>Had</p>"))
	a.CreateClipping(t, memory, "http://example.com/new")
	wantLines(t, fetchRun(t, a, "--limit=0"), "Found 1 web clipping(s) to fetch.")
	if r := internet.Requests(); len(r) != 1 || r[0].URI != "/new" {
		t.Errorf("sent %v", r)
	}
	if c := clippingRow(t, a, done.ID); c.Content != store.NewText("<p>Had</p>") || c.FetchAttempts != 0 {
		t.Errorf("row %+v", c)
	}
}

func TestFetchClippingContent_ClippingsFetchContent_HandlesFetchFailuresGracefullyAndContinues(t *testing.T) {
	a, internet, memory := fetchApp(t, nil)
	internet.Set("down.example", "93.184.215.15")
	internet.Down("93.184.215.15")
	bad := a.CreateClipping(t, memory, "http://down.example/")
	a.CreateClipping(t, memory, "http://example.com/")
	out := fetchRun(t, a, "--limit=0")
	wantLines(t, out, "Found 2 web clipping(s) to fetch.", "  Fetched: http://example.com/",
		"Fetched 1/2 clippings. 1 failed.", "1 clipping(s) still need content.")
	if !strings.Contains(out, "\n  Failed: http://down.example/ \u2014 ") {
		t.Errorf("no Failed line:\n%s", out)
	}
	if !strings.Contains(a.Logs(), "Content fetch failed for WebClipping #"+strconv.FormatInt(bad.ID, 10)) {
		t.Errorf("not logged:\n%s", a.Logs())
	}
}

func TestFetchClippingContent_ClippingsFetchContent_RespectsTheLimitOption(t *testing.T) {
	a, internet, memory := fetchApp(t, nil)
	for _, p := range []string{"1", "2", "3"} {
		a.CreateClipping(t, memory, "http://example.com/"+p)
	}
	wantLines(t, fetchRun(t, a, "--limit=1"), "Found 1 web clipping(s) to fetch.", "2 clipping(s) still need content.")
	if n := len(internet.Requests()); n != 1 {
		t.Errorf("%d requests", n)
	}
}

func TestFetchClippingContent_ClippingsFetchContent_IncrementsFetchAttemptsOnEachTry(t *testing.T) {
	a, _, memory := fetchApp(t, func(http.ResponseWriter, *http.Request) {})
	c := a.CreateClipping(t, memory, "http://example.com/")
	fetchRun(t, a)
	if n := clippingRow(t, a, c.ID).FetchAttempts; n != 1 {
		t.Errorf("attempts %d", n)
	}
	fetchRun(t, a)
	if n := clippingRow(t, a, c.ID).FetchAttempts; n != 2 {
		t.Errorf("attempts %d after a second run", n)
	}
}

func TestFetchClippingContent_ClippingsFetchContent_SkipsClippingsThatHaveReachedMaxAttempts(t *testing.T) {
	a, _, memory := fetchApp(t, nil)
	c := a.CreateClipping(t, memory, "http://example.com/")
	execOn(t, a, "UPDATE web_clippings SET fetch_attempts = 14 WHERE id = ?", c.ID)
	if out := fetchRun(t, a); out != "All web clippings already have content.\n" {
		t.Errorf("output %q", out)
	}
}

func TestFetchClippingContent_ClippingsFetchContent_WarnsWhenContentExtractionReturnsEmpty(t *testing.T) {
	a, _, memory := fetchApp(t, func(http.ResponseWriter, *http.Request) {})
	a.CreateClipping(t, memory, "http://example.com/")
	wantLines(t, fetchRun(t, a), "  No content: http://example.com/", "Fetched 0/1 clippings. 1 failed.")
}

// longPage serves a page of as many bytes as the path says.
func longPage(w http.ResponseWriter, r *http.Request) {
	const page = "<title>Long</title><body><p>start</p></body><!--"
	n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
	_, _ = io.WriteString(w, page+strings.Repeat("x", n-len(page)-3)+"-->")
}

func TestFetchClippingContent_ClippingsFetchContentSizeLimit_ArchivesAPageOfExactly5MiB(t *testing.T) {
	a, _, memory := fetchApp(t, longPage)
	c := a.CreateClipping(t, memory, "http://example.com/"+strconv.Itoa(netguard.MaxBodyBytes))
	fetchRun(t, a)
	if got := clippingRow(t, a, c.ID); got.Content != store.NewText("<p>start</p>") || got.Title != store.NewText("Long") {
		t.Errorf("content %q, title %q", got.Content.V, got.Title.V)
	}
}

func TestFetchClippingContent_ClippingsFetchContentSizeLimit_RefusesALongerPageCountingTheAttemptWithoutLoggingAnError(t *testing.T) {
	a, _, memory := fetchApp(t, longPage)
	url := "http://example.com/" + strconv.Itoa(netguard.MaxBodyBytes+1)
	c := a.CreateClipping(t, memory, url)
	wantLines(t, fetchRun(t, a), "  No content: "+url)
	wantNoErrorLog(t, a)
	if got := clippingRow(t, a, c.ID); got.Content.Valid || got.Title.Valid || got.FetchAttempts != 1 {
		t.Errorf("row content %v, title %v, attempts %d", got.Content.Valid, got.Title.Valid, got.FetchAttempts)
	}
}

// --limit is read with PHP's (int) cast; a limit of 0 or below is none.
func TestCLI_FetchLimitCast(t *testing.T) {
	for _, c := range []struct {
		args []string
		want int64
	}{
		{nil, 10},
		{[]string{"--limit=3"}, 3},
		{[]string{"--limit", "3"}, 3},
		{[]string{"--limit=0"}, 0},
		{[]string{"--limit=-3"}, -3},
		{[]string{"--limit=abc"}, 0},
		{[]string{"--limit="}, 0},
		{[]string{"--limit=2x"}, 2},
		{[]string{"--limit=5e2"}, 500},
		{[]string{"--limit= 7"}, 7},
		{[]string{"--limit=1", "--limit=2"}, 2},
		{[]string{"--limit"}, 0},
	} {
		if got, err := parseFetchLimit(c.args); err != nil || got != c.want {
			t.Errorf("%q: %d, %v; want %d", c.args, got, err, c.want)
		}
	}
}

// A --limit with no value is Symfony's optional value: no limit. What
// follows it with a dash is not its value.
func TestCLI_FetchBareLimit(t *testing.T) {
	a, _, memory := fetchApp(t, nil)
	for range 11 {
		a.CreateClipping(t, memory, "http://example.com/")
	}
	wantLines(t, fetchRun(t, a, "--limit"), "Found 11 web clipping(s) to fetch.", "Fetched 11/11 clippings. 0 failed.")
	for _, args := range [][]string{
		{"clippings"}, {"clippings", "screenshots"}, {"clippings", "fetch-content", "now"},
		{"clippings", "fetch-content", "--limit", "-1"}, {"clippings", "fetch-content", "--force"},
	} {
		if code, _, errOut := run(t, backupEnv(a), args...); code != 2 || !strings.Contains(errOut, "clippings fetch-content") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}

// The command through Main, with its own app and the real network code:
// a private address is refused without any connection.
func TestCLI_FetchContentCommand(t *testing.T) {
	a, _, memory := fetchApp(t, nil)
	a.CreateClipping(t, memory, "http://127.0.0.1/")
	code, out, errOut := run(t, backupEnv(a), "clippings", "fetch-content")
	want := "Found 1 web clipping(s) to fetch.\n  No content: http://127.0.0.1/\nFetched 0/1 clippings. 1 failed.\n1 clipping(s) still need content.\n"
	if code != 0 || out != want || errOut != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// Every line is markup to Symfony, a stored URL in it included: the first
// warning registers a "warning" style, and a close tag that matches no open
// style ends the command.
func TestCLI_FetchURLsAreConsoleMarkup(t *testing.T) {
	a, _, memory := fetchApp(t, func(http.ResponseWriter, *http.Request) {})
	a.CreateClipping(t, memory, "http://127.0.0.1/<warning>x")
	wantLines(t, fetchRun(t, a), "  No content: http://127.0.0.1/x")

	bad := a.CreateClipping(t, memory, "http://127.0.0.1/</error>")
	a.CreateClipping(t, memory, "http://127.0.0.1/after")
	var out bytes.Buffer
	err := fetchContent(context.Background(), a.App, IO{In: strings.NewReader(""), Out: &out}, 0)
	if err == nil || err.Error() != "Incorrectly nested style tag found." {
		t.Errorf("err %v, output %q", err, out.String())
	}
	if n := clippingRow(t, a, bad.ID+1).FetchAttempts; n != 0 {
		t.Errorf("the run went on: %d attempts", n)
	}
}

// The error of a failed fetch can quote the server. None of it is markup: a
// style tag there would otherwise end the run before the next clipping.
func TestFetchClippings_AServersWordsAreNotConsoleMarkup(t *testing.T) {
	heads := map[string]string{
		"/status": "HTTP/1.1 999 <fg=nope>x</>",
		"/header": "HTTP/1.1 200 OK\r\n</error>",
		"/length": "HTTP/1.1 200 OK\r\nContent-Length: </info>\x1b[2J\\",
	}
	a, _, memory := fetchApp(t, func(w http.ResponseWriter, r *http.Request) {
		head, ok := heads[r.URL.Path]
		if !ok {
			_, _ = io.WriteString(w, "<body><p>Fine</p></body>")
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, head+"\r\n\r\n")
	})
	for _, path := range []string{"/status", "/header", "/length", "/fine"} {
		a.CreateClipping(t, memory, "http://example.com"+path)
	}
	out := fetchRun(t, a)
	wantLines(t, out, "  Fetched: http://example.com/fine", "Fetched 1/4 clippings. 3 failed.")
	for _, quoted := range []string{"<fg=nope>x</>", "</error>", "</info>"} {
		if !strings.Contains(out, quoted) {
			t.Errorf("output lacks %q:\n%s", quoted, out)
		}
	}
	if strings.ContainsRune(out, '\x1b') {
		t.Errorf("an escape reached the output: %q", out)
	}
}

func TestConsoleLiteral(t *testing.T) {
	f := &consoleFormatter{warned: true}
	for in, want := range map[string]string{
		`<info>x</info>`:    `<info>x</info>`,
		`</error>`:          `</error>`,
		`<<fg=nope>>`:       `<<fg=nope>>`,
		`ends with \`:       `ends with \`,
		`two \\`:            `two \\`,
		"a\r\nb\x1b\u009bc": "a  b  c",
	} {
		got, err := f.format("<warning>" + consoleLiteral(in) + "</warning>")
		if err != nil || got != want || len(f.stack) != 0 {
			t.Errorf("%q printed as %q, %v, with %d styles left open", in, got, err, len(f.stack))
		}
	}
}
