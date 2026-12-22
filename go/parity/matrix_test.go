package parity

import (
	"bufio"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/parity/harness"
)

// The generated route matrix (architecture 2.9, 13.7): every route against
// every session state, with the status, the Location and the cookies set or
// forgotten that the PHP app answers. testdata/matrix.tsv holds what PHP
// answered; this test runs it against the target, and
// internal/web.TestMatrix_RoutesMatchTable runs it against the Go server in
// process.
//
// A line whose request reaches a handler that a later phase ports carries
// that phase and is skipped on the Go target until GO_PHASE reaches it; on
// PHP every line runs. Regenerate the table from PHP 8.5 with
//
//	go test ./parity -run TestMatrix_TargetMatchesTable -update

var updateMatrix = flag.Bool("update", false, "rewrite a matrix table of testdata from the PHP app")

// The table of an instance as it is, and of a demo one (TestDemo_Matrix).
const (
	matrixFile     = "testdata/matrix.tsv"
	demoMatrixFile = "testdata/matrix-demo.tsv"
)

// matrixStates are the session states a request is sent in:
//
//   - anonymous: no cookie and no CSRF token, so every unsafe request on a
//     row with a session answers the 419 of the CSRF step: a row that
//     forgot that step fails here;
//   - guest: a guest session (the client first loads /login), an unsafe
//     request sending its token;
//   - member, admin: signed in through the login form and an email
//     two-factor challenge passed with a recovery code (the challenge page
//     is where the CSRF token comes from: no other page a signed-in user
//     reaches renders one before phase 5);
//   - pending: signed in, the two-factor challenge not passed;
//   - deactivated, stale: a member whose row was then deactivated, or whose
//     session epoch was then bumped (another device revoked the sessions);
//   - remember: a member without two-factor whose only credential is the
//     remember-me cookie (a token-bearing request first loads /login as a
//     guest, then sends the cookie along).
var matrixStates = []string{"anonymous", "guest", "member", "admin", "pending", "deactivated", "stale", "remember"}

// matrixPublicFiles are the patterns of the files nginx serves from public/
// (Go's publicFiles).
var matrixPublicFiles = []string{"/sw.js", "/robots.txt", "/favicon.ico", "/favicon.svg", "/favicon-96x96.png", "/apple-touch-icon.png", "/icons/{name}"}

// matrixRoute is one route of the matrix.
type matrixRoute struct {
	method, uri string // as routes.json lists them, the URI with a leading slash: "GET", "/media/{filename}"
	path        string // what is requested
	access      string // static, public, guest, auth, member or admin
	bound       bool   // a model binding, which a missing id answers with 404
	phase       int    // the phase that ports the handler
}

func (r matrixRoute) key() string { return r.method + " " + r.uri }

// matrixHandlerPhase is the phase that ports a route's handler: every
// route not listed here was ported by phase 4.
func matrixHandlerPhase(method, uri string) int {
	switch method + " " + uri {
	case "GET /", "GET /memories/create", "POST /memories", "DELETE /memories/{memory}":
		return 5
	case "GET /media/{filename}", "POST /uploads/init", "POST /uploads/{uploadSession}/chunk", "DELETE /uploads/{uploadSession}":
		return 6
	case "GET /search":
		return 7
	case "GET /url-check", "GET /settings/screenshots/status":
		return 8
	}
	if strings.HasPrefix(uri, "/settings") {
		return 9
	}
	return 4
}

// matrixSample fills a route's parameters with values no row has, so a
// bound route answers 404 from its binding: nothing is created, updated or
// deleted, and no handler runs.
func matrixSample(uri string) string {
	return routeParamRE.ReplaceAllStringFunc(uri, func(m string) string {
		switch strings.Trim(m, "{}?") {
		case "uploadSession":
			return "00000000-0000-4000-8000-000000000000"
		case "token":
			return strings.Repeat("a", 64)
		case "filename":
			return "missing.jpg"
		case "version":
			return "0000000000000000"
		case "path":
			return "css/app.css"
		case "name":
			return "icon-192.png"
		default:
			return "999999"
		}
	})
}

// matrixRoutes are the rows of routes.json, without the one Go does not
// register (planned difference 2, which internal/web asserts is a 404),
// then the public files.
func matrixRoutes(t *testing.T) []matrixRoute {
	t.Helper()
	var out []matrixRoute
	for _, r := range routeGolden(t) {
		uri := "/" + strings.TrimPrefix(r.URI, "/")
		if uri == "/settings/screenshots/uninstall" {
			continue
		}
		access := "public"
		switch {
		case len(r.Middleware) == 0:
			access = "static"
		case r.has(`App\Http\Middleware\RequireAdmin`):
			access = "admin"
		case r.has(`App\Http\Middleware\EnsureTwoFactorChallenge`):
			access = "member"
		case r.has(`Illuminate\Auth\Middleware\Authenticate`):
			access = "auth"
		case r.has(`Illuminate\Auth\Middleware\RedirectIfAuthenticated`):
			access = "guest"
		}
		for _, m := range r.Methods {
			if m == http.MethodHead {
				continue
			}
			out = append(out, matrixRoute{method: m, uri: uri, path: matrixSample(uri), access: access,
				bound: len(r.Bindings) > 0, phase: matrixHandlerPhase(m, uri)})
		}
	}
	for _, p := range matrixPublicFiles {
		out = append(out, matrixRoute{method: http.MethodGet, uri: p, path: matrixSample(p), access: "static", phase: 4})
	}
	for _, r := range out {
		if r.phase > 4 && r.access != "member" && r.access != "admin" {
			t.Fatalf("%s: matrixLinePhase knows the gates of member and admin routes only", r.key())
		}
	}
	return out
}

// matrixLinePhase is the phase from which the Go app must answer a line as
// PHP does: the route's handler phase when the request gets past every
// gate to the handler, otherwise 4, the phase of the gates.
func matrixLinePhase(r matrixRoute, state string) int {
	if r.phase <= 4 || r.bound {
		return 4
	}
	switch {
	case r.access == "admin" && state == "admin",
		r.access == "member" && (state == "member" || state == "admin" || state == "remember"):
		return r.phase
	}
	return 4
}

// matrixLine is one line of testdata/matrix.tsv.
type matrixLine struct {
	Route, Path, State string
	Phase, Status      int
	Location, Cookies  string
}

func (l matrixLine) key() string { return l.Route + " | " + l.State }

func (l matrixLine) String() string {
	return strings.Join([]string{l.Route, l.Path, l.State, strconv.Itoa(l.Phase), strconv.Itoa(l.Status),
		dash(l.Location), dash(l.Cookies)}, "\t")
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func undash(s string) string {
	if s == "-" {
		return ""
	}
	return s
}

func readMatrix(t *testing.T, file string) []matrixLine {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatalf("%v (generate it with -update on the PHP target)", err)
	}
	defer f.Close()
	var out []matrixLine
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		cols := strings.Split(text, "\t")
		if len(cols) != 7 {
			t.Fatalf("%s:%d: want 7 columns, got %d", file, n, len(cols))
		}
		phase, err1 := strconv.Atoi(cols[3])
		status, err2 := strconv.Atoi(cols[4])
		if err1 != nil || err2 != nil {
			t.Fatalf("%s:%d: phase %q, status %q", file, n, cols[3], cols[4])
		}
		out = append(out, matrixLine{Route: cols[0], Path: cols[1], State: cols[2], Phase: phase, Status: status,
			Location: undash(cols[5]), Cookies: undash(cols[6])})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func writeMatrix(t *testing.T, file string, lines []matrixLine) {
	t.Helper()
	var b strings.Builder
	b.WriteString("# The route matrix as the PHP app answers it (architecture 2.9). Generated, never edited by hand:\n")
	fmt.Fprintf(&b, "#   go test ./parity -run '^%s$' -update\n", t.Name())
	b.WriteString("# A line whose phase is above parity/GO_PHASE reaches a handler a later phase ports: Go skips it.\n")
	b.WriteString("# Cookies are by role (session, remember, device), each set or forget.\n")
	b.WriteString("# route\tpath\tstate\tphase\tstatus\tlocation\tcookies\n")
	for _, l := range lines {
		b.WriteString(l.String())
		b.WriteByte('\n')
	}
	if err := os.WriteFile(file, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// matrixCookieRole names a cookie by what it is, so both apps' names
// compare: Laravel's klog-session and remember_web_<sha1>, Go's
// klog_session and klog_remember. Any other cookie keeps its name.
func matrixCookieRole(name string) string {
	switch {
	case name == "klog-session" || name == "klog_session":
		return "session"
	case isRememberCookie(name):
		return "remember"
	case name == "two_factor_remember":
		return "device"
	}
	return name
}

// matrixCookies lists the cookies a response sets or forgets, by role and
// sorted: "remember=forget,session=set".
func matrixCookies(h http.Header) string {
	seen := map[string]string{}
	for _, ck := range (&http.Response{Header: h}).Cookies() {
		verb := "set"
		if ck.MaxAge < 0 || ck.Value == "" || ck.Value == "deleted" {
			verb = "forget"
		}
		seen[matrixCookieRole(ck.Name)] = verb
	}
	var out []string
	for name, verb := range seen {
		out = append(out, name+"="+verb)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

const (
	matrixPassword = "matrix-password"
	matrixRecovery = "MATRX-00000"
)

// matrixRequest puts a client in state and sends the route's request. Each
// call uses its own user, so no line depends on another.
func matrixRequest(t *testing.T, app *harness.Instance, r matrixRoute, state string, n int) *harness.Response {
	t.Helper()
	c := app.NewClient(t)
	c.AllowShellRoutes()
	unsafe := r.method != http.MethodGet
	email := fmt.Sprintf("%s-%d@example.test", state, n)
	header := map[string]string{}
	var token string
	switch state {
	case "anonymous":
	case "guest":
		token = c.Token("/login")
	case "member", "admin", "deactivated", "stale":
		role := "member"
		if state == "admin" {
			role = "admin"
		}
		id := app.CreateUser(harness.User{Email: email, Password: matrixPassword, Role: role, TwoFactor: "email",
			RecoveryCodes: []string{matrixRecovery}})
		wantRedirect(t, c.Login(email, matrixPassword), "/")
		const challenge = "/two-factor/challenge"
		token = c.Token(challenge)
		wantRedirect(t, c.Post(challenge, url.Values{"_token": {token}, "code": {matrixRecovery}, "recovery": {"1"}}), "/")
		switch state {
		case "deactivated":
			app.SQL(fmt.Sprintf("UPDATE users SET deactivated_at = '2020-01-02 00:00:00', session_invalidated_at = '2020-01-02 00:00:00' WHERE id = %d", id))
		case "stale":
			app.SQL(fmt.Sprintf("UPDATE users SET session_epoch = session_epoch + 1, session_invalidated_at = '2020-01-02 00:00:00' WHERE id = %d", id))
		}
	case "pending":
		app.CreateUser(harness.User{Email: email, Password: matrixPassword, TwoFactor: "email"})
		wantRedirect(t, c.Login(email, matrixPassword), "/")
		if unsafe {
			token = c.Token("/two-factor/challenge")
		}
	case "remember":
		app.CreateUser(harness.User{Email: email, Password: matrixPassword})
		other := app.NewClient(t)
		wantRedirect(t, loginRemembered(t, other, email, matrixPassword), "/")
		ck := rememberCookie(t, other)
		if unsafe {
			token = c.Token("/login")
		}
		header["Cookie"] = ck.Name + "=" + ck.Value
	default:
		t.Fatalf("unknown state %q", state)
	}
	k := call{method: r.method, path: r.path, header: header}
	if unsafe {
		k.form = url.Values{}
		if state != "anonymous" {
			k.form.Set("_token", token)
		}
	}
	return send(t, app, c, k)
}

// TestMatrix_TargetMatchesTable sends every line of the matrix to the
// target and compares the status, the Location path and the cookies.
func TestMatrix_TargetMatchesTable(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	matrixAgainst(t, matrixFile, false)
}

// matrixAgainst runs, or with -update writes, one table.
func matrixAgainst(t *testing.T, file string, demo bool) {
	t.Helper()
	target, err := harness.Target()
	if err != nil {
		t.Fatal(err)
	}
	routes := matrixRoutes(t)
	want := map[string]matrixLine{}
	if *updateMatrix {
		if target != harness.TargetPHP {
			t.Fatal("-update writes the table from the PHP app: run it without -target=go")
		}
		matrixRequirePHP85(t)
	} else {
		for _, l := range readMatrix(t, file) {
			if _, dup := want[l.key()]; dup {
				t.Fatalf("%s: %s is listed twice", file, l.key())
			}
			want[l.key()] = l
		}
		if len(want) != len(routes)*len(matrixStates) {
			t.Errorf("%s has %d lines, the routes and states make %d: regenerate it with -update",
				file, len(want), len(routes)*len(matrixStates))
		}
	}
	goPhase, err := harness.GoPhase()
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	got := map[string]matrixLine{}
	skipped := 0
	t.Run("states", func(t *testing.T) {
		for _, state := range matrixStates {
			t.Run(state, func(t *testing.T) {
				t.Parallel()
				app := harness.New(t, harness.Options{Demo: demo, Env: map[string]string{"QUEUE_CONNECTION": "database"}})
				// Go's screenshots install queues a browser check, and the
				// instance has no browser: the failed check would be logged.
				// A check already queued makes the route refuse, with the
				// same redirect. PHP's job is queued and never run.
				if app.Target == harness.TargetGo {
					app.SQL(fmt.Sprintf(`INSERT INTO kv (key, value) VALUES ('screenshots.install.status',
'{"state":"queued","action":"install","state_changed_at":%d}')`, time.Now().Unix()))
				}
				for n, r := range routes {
					line := matrixLine{Route: r.key(), Path: r.path, State: state, Phase: matrixLinePhase(r, state)}
					w, listed := want[line.key()]
					if !*updateMatrix {
						if !listed {
							t.Errorf("%s: no line in %s: regenerate it with -update", line.key(), file)
							continue
						}
						if w.Path != line.Path || w.Phase != line.Phase {
							t.Errorf("%s: the table has path %s phase %d, the routes give %s phase %d: regenerate it with -update",
								line.key(), w.Path, w.Phase, line.Path, line.Phase)
						}
						if target == harness.TargetGo && line.Phase > goPhase {
							mu.Lock()
							skipped++
							mu.Unlock()
							continue
						}
					}
					if status, location, ok := matrixGoDifference(line.Route, state); ok && target == harness.TargetGo && !*updateMatrix {
						w.Status, w.Location = status, location
					}
					resp := matrixRequest(t, app, r, state, n)
					line.Status, line.Location, line.Cookies = resp.Status, resp.Location(), matrixCookies(resp.Header)
					if *updateMatrix {
						mu.Lock()
						got[line.key()] = line
						mu.Unlock()
						continue
					}
					if line.Status != w.Status || line.Location != w.Location || line.Cookies != w.Cookies {
						t.Errorf("%s %s\n got: %d %s %s\nwant: %d %s %s", line.State, line.Route,
							line.Status, dash(line.Location), dash(line.Cookies), w.Status, dash(w.Location), dash(w.Cookies))
					}
				}
			})
		}
	})
	if skipped > 0 {
		t.Logf("%d lines reach a handler of a phase above %d and were skipped", skipped, goPhase)
	}
	if *updateMatrix && !t.Failed() {
		var lines []matrixLine
		for _, r := range routes {
			for _, state := range matrixStates {
				lines = append(lines, got[r.key()+" | "+state])
			}
		}
		writeMatrix(t, file, lines)
	}
}

// matrixGoDifference is where the Go app answers otherwise than the table,
// which is PHP's. Planned difference 1: the authenticator needs no add-on in
// Go, so to a signed-in user its setup page asks for the password, where PHP
// without the add-on answers 404.
func matrixGoDifference(route, state string) (status int, location string, ok bool) {
	if route == "GET /settings/two-factor/authenticator/setup" && (state == "member" || state == "admin" || state == "remember") {
		return http.StatusFound, "/settings", true
	}
	return 0, "", false
}

// matrixRequirePHP85 refuses to write the table from another PHP than
// production's, as tools/golden does.
func matrixRequirePHP85(t *testing.T) {
	t.Helper()
	out, err := exec.Command(harness.PHPBin(), "-r", "echo PHP_MAJOR_VERSION.'.'.PHP_MINOR_VERSION;").Output()
	if err != nil {
		t.Fatalf("%s: %v", harness.PHPBin(), err)
	}
	if v := strings.TrimSpace(string(out)); v != "8.5" {
		t.Fatalf("-update needs PHP 8.5 (production's), %s is %s: set KLOG_PHP_BIN", harness.PHPBin(), v)
	}
}

// TestMatrix_CoversEveryRoute: every route of routes.json, but the one Go
// does not register, is a row of the matrix, once per method.
func TestMatrix_CoversEveryRoute(t *testing.T) {
	routes := matrixRoutes(t)
	keys := map[string]bool{}
	for _, r := range routes {
		if keys[r.key()] {
			t.Errorf("%s is in the matrix twice", r.key())
		}
		keys[r.key()] = true
	}
	for _, r := range routeGolden(t) {
		for _, m := range r.Methods {
			k := m + " /" + strings.TrimPrefix(r.URI, "/")
			if m != http.MethodHead && !keys[k] && k != "POST /settings/screenshots/uninstall" {
				t.Errorf("%s is not in the matrix", k)
			}
		}
	}
	if !slices.ContainsFunc(routes, func(r matrixRoute) bool { return r.access == "admin" && r.phase > 4 }) {
		t.Error("no admin route of a later phase: the phase marks are not exercised")
	}
}
