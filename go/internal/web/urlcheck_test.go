package web_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/netguard"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// GET /url-check (UrlCheckController, CheckUrlRequest). PHP's tests fake the
// HTTP client; here the real one runs against testkit's fake internet, over
// http since its server holds no certificate.

// publicAddr is an address netguard lets through.
const publicAddr = "93.184.215.14"

// newChecker is a signed-in client of an app whose internet knows hosts.
func newChecker(t *testing.T, handler http.HandlerFunc, hosts ...string) (*testkit.Client, *testkit.Internet) {
	t.Helper()
	internet := testkit.NewInternet(t, handler)
	for _, h := range hosts {
		internet.Set(h, publicAddr)
	}
	a := testkit.New(t, testkit.WithInternet(internet))
	return a.Client(t).ActingAs(a.CreateUser(t, "ana@example.test", store.RoleMember)), internet
}

func statuses(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

func checkURL(t *testing.T, cl *testkit.Client, target string) *testkit.Response {
	t.Helper()
	return cl.Get("/url-check?url="+url.QueryEscape(target), "Accept", "application/json")
}

func wantCheck(t *testing.T, cl *testkit.Client, target, want string) {
	t.Helper()
	if got := checkURL(t, cl, target).Status(http.StatusOK).Text(); got != want {
		t.Errorf("%s: %s, want %s", target, got, want)
	}
}

const (
	reached  = `{"ok":true,"status":200,"reason":null}`
	noAnswer = `{"ok":false,"status":0,"reason":"unreachable"}`
)

func requestLines(internet *testkit.Internet) []string {
	var out []string
	for _, r := range internet.Requests() {
		out = append(out, r.Method+" "+r.Host+r.URI)
	}
	return out
}

func TestUrlCheckController_RedirectsGuestsToLogin(t *testing.T) {
	a := testkit.New(t)
	a.Client(t).Get("/url-check?url=https://example.com").RedirectsTo("/login")
}

func TestUrlCheckController_UrlCheckAuthenticated_ReportsOkForA2xxResponse(t *testing.T) {
	cl, internet := newChecker(t, statuses(200), "example.com")
	wantCheck(t, cl, "http://example.com", reached)
	r := internet.Requests()
	if len(r) != 1 || r[0].Method != "HEAD" || r[0].Header.Get("User-Agent") != "Klog/1.0 (URL check)" {
		t.Errorf("sent %v", r)
	}
}

func TestUrlCheckController_UrlCheckAuthenticated_FollowsRedirectsAndReportsTheFinalStatus(t *testing.T) {
	cl, internet := newChecker(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "first.example" {
			http.Redirect(w, r, "http://second.example/final", http.StatusMovedPermanently)
		}
	}, "first.example", "second.example")
	wantCheck(t, cl, "http://first.example/", reached)
	want := []string{"HEAD first.example/", "HEAD second.example/final"}
	if got := requestLines(internet); !slices.Equal(got, want) {
		t.Errorf("sent %q", got)
	}
}

func wantStatusCheck(t *testing.T, code int, want string) {
	t.Helper()
	cl, _ := newChecker(t, statuses(code), "example.com")
	wantCheck(t, cl, "http://example.com", want)
}

func TestUrlCheckController_UrlCheckAuthenticated_ReportsAuthReasonFor401(t *testing.T) {
	wantStatusCheck(t, 401, `{"ok":false,"status":401,"reason":"auth"}`)
}

func TestUrlCheckController_UrlCheckAuthenticated_ReportsAuthReasonFor403(t *testing.T) {
	wantStatusCheck(t, 403, `{"ok":false,"status":403,"reason":"auth"}`)
}

func TestUrlCheckController_UrlCheckAuthenticated_ReportsUnreachableFor404(t *testing.T) {
	wantStatusCheck(t, 404, `{"ok":false,"status":404,"reason":"unreachable"}`)
}

func TestUrlCheckController_UrlCheckAuthenticated_ReportsUnreachableFor500(t *testing.T) {
	wantStatusCheck(t, 500, `{"ok":false,"status":500,"reason":"unreachable"}`)
}

func TestUrlCheckController_UrlCheckAuthenticated_ReportsUnreachableWhenTheConnectionFails(t *testing.T) {
	cl, internet := newChecker(t, statuses(200), "example.com")
	internet.Down(publicAddr)
	wantCheck(t, cl, "http://example.com", noAnswer)
	if len(internet.Dialed()) == 0 {
		t.Error("nothing was dialed")
	}
	wantCheck(t, cl, "http://unknown.example/", noAnswer)
}

func TestUrlCheckController_UrlCheckAuthenticated_FallsBackToAGETWithATinyRangeWhenHEADReturns405(t *testing.T) {
	cl, internet := newChecker(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}, "example.com")
	wantCheck(t, cl, "http://example.com", reached)
	r := internet.Requests()
	if len(r) != 2 || r[1].Method != "GET" || r[1].Header.Get("Range") != "bytes=0-0" {
		t.Errorf("sent %v", r)
	}
}

func wantInvalid(t *testing.T, query string) {
	t.Helper()
	cl, internet := newChecker(t, statuses(200))
	var answer struct{ Errors map[string][]string }
	cl.Get("/url-check"+query, "Accept", "application/json").Status(http.StatusUnprocessableEntity).JSON(&answer)
	if len(answer.Errors["url"]) == 0 {
		t.Errorf("%q: errors %v, want one for url", query, answer.Errors)
	}
	if len(internet.Dialed()) != 0 {
		t.Errorf("%q: dialed %v", query, internet.Dialed())
	}
}

func TestUrlCheckController_UrlCheckAuthenticated_RejectsMissingUrl(t *testing.T) {
	wantInvalid(t, "")
}

func TestUrlCheckController_UrlCheckAuthenticated_RejectsNonHttpSchemes(t *testing.T) {
	wantInvalid(t, "?url=ftp://example.com")
}

func TestUrlCheckController_UrlCheckAuthenticated_RejectsMalformedUrls(t *testing.T) {
	wantInvalid(t, "?url=not-a-url")
}

// wantRefused checks that target is unreachable and nothing was sent for it.
func wantRefused(t *testing.T, target string, hosts map[string][]string) {
	t.Helper()
	cl, internet := newChecker(t, statuses(200))
	for h, addrs := range hosts {
		internet.Set(h, addrs...)
	}
	wantCheck(t, cl, target, noAnswer)
	if len(internet.Dialed()) != 0 || len(internet.Requests()) != 0 {
		t.Errorf("%s: dialed %v, sent %v", target, internet.Dialed(), internet.Requests())
	}
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsLoopbackIPsWithoutMakingAnyRequest(t *testing.T) {
	wantRefused(t, "http://127.0.0.1/", nil)
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsLinkLocalIPsCloudMetadataService(t *testing.T) {
	wantRefused(t, "http://169.254.169.254/latest/meta-data/", nil)
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsRFC1918IPs100008(t *testing.T) {
	wantRefused(t, "http://10.0.0.1/", nil)
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsRFC1918IPs1921680016(t *testing.T) {
	wantRefused(t, "http://192.168.1.1/", nil)
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsRFC1918IPs172160012(t *testing.T) {
	wantRefused(t, "http://172.16.0.1/", nil)
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsIPv6Loopback(t *testing.T) {
	wantRefused(t, "http://[::1]/", nil)
}

func TestUrlCheckController_UrlCheckSSRFProtection_RejectsWhenAnyResolvedIPIsPrivateMixedResultHostname(t *testing.T) {
	wantRefused(t, "http://rebind.attacker.example/",
		map[string][]string{"rebind.attacker.example": {publicAddr, "10.0.0.1"}})
}

func wantReached(t *testing.T, target, dialed string) {
	t.Helper()
	cl, internet := newChecker(t, statuses(200))
	wantCheck(t, cl, target, reached)
	if got := internet.Dialed(); !slices.Equal(got, []string{dialed}) {
		t.Errorf("%s: dialed %v", target, got)
	}
}

func TestUrlCheckController_UrlCheckSSRFProtection_AllowsPublicIPLiterals(t *testing.T) {
	wantReached(t, "http://1.1.1.1/", "1.1.1.1:80")
}

func TestUrlCheckController_UrlCheckSSRFProtection_AcceptsPublicIPv6LiteralURLs(t *testing.T) {
	wantReached(t, "http://[2606:4700:4700::1111]/", "[2606:4700:4700::1111]:80")
}

func TestUrlCheckController_UrlCheckSSRFProtection_ReportsUnreachableWhenRedirectsExceedTheHopCap(t *testing.T) {
	cl, internet := newChecker(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/loop", http.StatusFound)
	}, "example.com")
	wantCheck(t, cl, "http://example.com/start", noAnswer)
	if n := len(internet.Requests()); n != 6 {
		t.Errorf("sent %d requests, want the first and five redirects", n)
	}
}

func TestUrlCheckController_UrlCheckSSRFProtection_BlocksRedirectsToNonPublicHosts(t *testing.T) {
	cl, internet := newChecker(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://internal.local/", http.StatusFound)
	}, "first.example")
	internet.Set("internal.local", "10.0.0.1")
	wantCheck(t, cl, "http://first.example/", noAnswer)
	if n := len(internet.Dialed()); n != 1 {
		t.Errorf("dialed %v", internet.Dialed())
	}
}

// refusedHead answers 405 to HEAD; to GET, a redirect with a body over the
// limit, or a body that does not end.
func refusedHead(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodHead:
		w.WriteHeader(http.StatusMethodNotAllowed)
	case r.URL.Path == "/large-redirect":
		w.Header().Set("Location", "/")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, strings.Repeat("a", netguard.MaxBodyBytes+1))
	default:
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "x")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}
}

func TestUrlCheckController_UrlCheckGETAfterARefusedHEAD_ConnectsToTheCheckedAddressAndReadsOnlyTheStatus(t *testing.T) {
	cl, internet := newChecker(t, refusedHead, "public.invalid")
	start := time.Now()
	wantCheck(t, cl, "http://public.invalid:8080/", reached)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s: the body was waited for", took)
	}
	if got := internet.Dialed(); !slices.Equal(got, []string{publicAddr + ":8080", publicAddr + ":8080"}) {
		t.Errorf("dialed %v", got)
	}
}

func TestUrlCheckController_UrlCheckGETAfterARefusedHEAD_GivesUpOnARedirectBodyPastTheSizeLimit(t *testing.T) {
	cl, _ := newChecker(t, refusedHead, "public.invalid")
	wantCheck(t, cl, "http://public.invalid/large-redirect", noAnswer)
}

// The bytes PHP answers, for each sequence of statuses the site gives.
func TestUrlCheck_Golden(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/url_check.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Data struct {
			Responses []struct {
				Sequence []any
				Sent     []struct{ Method, Range string }
				Body     string
			}
		}
	}
	if err := json.Unmarshal(b, &g); err != nil || len(g.Data.Responses) == 0 {
		t.Fatalf("golden: %v", err)
	}
	var mu sync.Mutex
	var queue []any
	cl, internet := newChecker(t, func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		next := queue[0]
		queue = queue[1:]
		mu.Unlock()
		if code, ok := next.(float64); ok {
			w.WriteHeader(int(code))
			return
		}
		// A connection that fails: closed with no answer.
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}, "site.invalid")
	sent := 0
	for _, c := range g.Data.Responses {
		mu.Lock()
		queue = slices.Clone(c.Sequence)
		mu.Unlock()
		wantCheck(t, cl, "http://site.invalid/", c.Body)
		all := internet.Requests()
		var got []struct{ Method, Range string }
		for _, r := range all[sent:] {
			got = append(got, struct{ Method, Range string }{r.Method, r.Header.Get("Range")})
		}
		sent = len(all)
		if !slices.Equal(got, c.Sent) {
			t.Errorf("%v: sent %v, PHP sent %v", c.Sequence, got, c.Sent)
		}
	}
}

// The check ends when its client leaves, and the request it made with it.
// The session is still saved, and leaving is no error.
func TestUrlCheck_EndsWhenTheClientLeaves(t *testing.T) {
	asked, ended := make(chan struct{}), make(chan struct{})
	internet := testkit.NewInternet(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(asked)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-time.After(10 * time.Second):
		}
	}))
	internet.Set("public.invalid", publicAddr)
	a := testkit.New(t, testkit.WithInternet(internet))
	cl := a.Client(t).ActingAs(a.CreateUser(t, "ana@example.test", store.RoleMember))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-asked
		cancel()
	}()
	start := time.Now()
	cl.Do(cl.Request(http.MethodGet, "/url-check?url="+url.QueryEscape("http://public.invalid/"), nil).WithContext(ctx)).
		Status(http.StatusOK)
	if logs := a.Logs(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("logged:\n%s", logs)
	}
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Error("the site is still being asked")
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("took %s", took)
	}
}
