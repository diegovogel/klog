package web_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/web"
)

// The generated route matrix (architecture 2.9) against the Go server in
// process. parity/testdata/matrix.tsv is what the PHP app answers for every
// route in every session state; the parity suite's
// TestMatrix_TargetMatchesTable writes it (-update) and runs it against
// either app over HTTP. The states are set up here exactly as there: the
// same forms, in the same order, so back() finds the same previous URL.

const (
	matrixTable    = "../../parity/testdata/matrix.tsv"
	matrixPhase    = "../../parity/GO_PHASE"
	matrixPassword = "matrix-password"
	matrixRecovery = "MATRX-00000"
)

// matrixNotPortedLog is the error line a not-ported handler logs.
var matrixNotPortedLog = `"msg":"` + web.ErrNotPorted.Error() + `"`

var matrixStates = []string{"anonymous", "guest", "member", "admin", "pending", "deactivated", "stale", "remember"}

// matrixLine is one line of the table.
type matrixLine struct {
	Route, Path, State string
	Phase, Status      int
	Location, Cookies  string
}

func matrixUndash(s string) string {
	if s == "-" {
		return ""
	}
	return s
}

func matrixRead(t *testing.T) []matrixLine {
	t.Helper()
	f, err := os.Open(matrixTable)
	if err != nil {
		t.Fatal(err)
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
			t.Fatalf("%s:%d: want 7 columns, got %d", matrixTable, n, len(cols))
		}
		phase, err1 := strconv.Atoi(cols[3])
		status, err2 := strconv.Atoi(cols[4])
		if err1 != nil || err2 != nil {
			t.Fatalf("%s:%d: phase %q, status %q", matrixTable, n, cols[3], cols[4])
		}
		out = append(out, matrixLine{Route: cols[0], Path: cols[1], State: cols[2], Phase: phase, Status: status,
			Location: matrixUndash(cols[5]), Cookies: matrixUndash(cols[6])})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("%s has no lines", matrixTable)
	}
	return out
}

func matrixGoPhase(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(matrixPhase)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatalf("%s: %v", matrixPhase, err)
	}
	return n
}

// matrixRouteKey is a row as the table names it: Laravel's URI pattern, so
// "/{$}" is "/" and "{path...}" is "{path}".
func matrixRouteKey(r web.Route) string {
	p := strings.ReplaceAll(r.Pattern, "{$}", "")
	p = strings.ReplaceAll(p, "...}", "}")
	if p == "" {
		p = "/"
	}
	return r.Method + " " + p
}

// matrixCookies lists the cookies a response sets or forgets by role, as
// the parity suite does: "remember=forget,session=set".
func matrixCookies(h http.Header) string {
	seen := map[string]string{}
	for _, ck := range (&http.Response{Header: h}).Cookies() {
		verb := "set"
		if ck.MaxAge < 0 || ck.Value == "" || ck.Value == "deleted" {
			verb = "forget"
		}
		name := ck.Name
		switch name {
		case session.CookieName:
			name = "session"
		case auth.RememberCookie:
			name = "remember"
		case auth.DeviceCookie:
			name = "device"
		}
		seen[name] = verb
	}
	var out []string
	for name, verb := range seen {
		out = append(out, name+"="+verb)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func matrixLocation(h http.Header) string {
	loc := h.Get("Location")
	if u, err := url.Parse(loc); err == nil && u.IsAbs() {
		return u.RequestURI()
	}
	return loc
}

// matrixState is one session state set up on a server: a fresh client per
// request, each with its own user.
type matrixState struct {
	t   *testing.T
	a   *testkit.App
	srv *web.Server
	n   int
}

func newMatrixState(t *testing.T) *matrixState {
	t.Helper()
	a := testkit.New(t)
	srv, err := web.New(a.Deps(t))
	if err != nil {
		t.Fatal(err)
	}
	return &matrixState{t: t, a: a, srv: srv}
}

func (m *matrixState) client() *testkit.Client { return testkit.NewClient(m.t, m.a, m.srv) }

func (m *matrixState) sql(query string, args ...any) {
	m.t.Helper()
	err := m.a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query, args...)
		return err
	})
	if err != nil {
		m.t.Fatal(err)
	}
}

func matrixWant(t *testing.T, step string, r *testkit.Response, to string) {
	t.Helper()
	if r.Code != http.StatusFound || matrixLocation(r.Header) != to {
		t.Fatalf("%s: got %d to %q, want 302 to %q", step, r.Code, matrixLocation(r.Header), to)
	}
}

func matrixLogin(t *testing.T, cl *testkit.Client, email string, extra ...string) {
	t.Helper()
	cl.Get("/login")
	form := url.Values{"email": {email}, "password": {matrixPassword}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	matrixWant(t, "login", cl.Post("/login", form), "/")
}

// prepare puts a fresh client in state, as the parity suite's
// matrixRequest does, and returns it with the CSRF token an unsafe request
// sends. device is the extra state of TestMatrix_GETHasNoSideEffects: a
// two-factor user at the challenge whose browser holds a remembered-device
// cookie.
func (m *matrixState) prepare(state string, unsafe bool) (*testkit.Client, string) {
	t := m.t
	t.Helper()
	m.n++
	cl := m.client()
	email := fmt.Sprintf("%s-%d@example.test", state, m.n)
	var token string
	switch state {
	case "anonymous":
	case "guest":
		cl.Get("/login")
		token = cl.Token()
	case "member", "admin", "deactivated", "stale":
		role := store.RoleMember
		if state == "admin" {
			role = store.RoleAdmin
		}
		u := m.a.CreateUser(t, email, role, testkit.Password(matrixPassword),
			testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes(matrixRecovery))
		matrixLogin(t, cl, email)
		cl.Get("/two-factor/challenge")
		token = cl.Token()
		matrixWant(t, "challenge", cl.Post("/two-factor/challenge", url.Values{"code": {matrixRecovery}, "recovery": {"1"}}), "/")
		switch state {
		case "deactivated":
			m.sql(`UPDATE users SET deactivated_at = ?, session_invalidated_at = ? WHERE id = ?`,
				"2020-01-02 00:00:00", "2020-01-02 00:00:00", u.ID)
		case "stale":
			m.sql(`UPDATE users SET session_epoch = session_epoch + 1, session_invalidated_at = ? WHERE id = ?`,
				"2020-01-02 00:00:00", u.ID)
		}
	case "pending", "device":
		u := m.a.CreateUser(t, email, store.RoleMember, testkit.Password(matrixPassword), testkit.TwoFactor(store.TwoFactorEmail))
		matrixLogin(t, cl, email)
		if unsafe {
			cl.Get("/two-factor/challenge")
			token = cl.Token()
		}
		if state == "device" {
			value, _, err := m.a.Auth().RememberDevice(context.Background(), u.ID)
			if err != nil {
				t.Fatal(err)
			}
			cl.SetCookie(auth.DeviceCookie, value)
			// A later use is a visible last_used_at.
			m.a.Clock().Advance(time.Minute)
		}
	case "remember":
		m.a.CreateUser(t, email, store.RoleMember, testkit.Password(matrixPassword))
		other := m.client()
		matrixLogin(t, other, email, "remember", "1")
		value, ok := other.Cookie(auth.RememberCookie)
		if !ok {
			t.Fatal("the remembered login set no remember cookie")
		}
		if unsafe {
			cl.Get("/login")
			token = cl.Token()
		}
		cl.SetCookie(auth.RememberCookie, value)
	default:
		t.Fatalf("unknown state %q", state)
	}
	return cl, token
}

// matrixSend is the line's request: a GET as it is, any other method with
// a urlencoded body carrying the token, if there is one (the anonymous
// state has none).
func matrixSend(cl *testkit.Client, method, path, token string) *testkit.Response {
	if method == http.MethodGet || method == http.MethodHead {
		return cl.Do(cl.Request(method, path, nil))
	}
	form := url.Values{}
	if token != "" {
		form.Set("_token", token)
	}
	r := cl.Request(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return cl.Do(r)
}

// TestMatrix_RoutesMatchTable runs every line of the table against the Go
// server. A line above GO_PHASE may still be the 500 of a handler a later
// phase ports: its gates answered as the line's state lets through, so the
// mark hides nothing else. Once that handler is ported (a phase in
// progress ports its handlers before GO_PHASE moves), the line must match.
// Every row of the table is in the matrix, and the PHP route Go does not
// register (planned difference 2) is a 404.
func TestMatrix_RoutesMatchTable(t *testing.T) {
	lines := matrixRead(t)
	goPhase := matrixGoPhase(t)

	rows := map[string]bool{}
	for _, r := range newMatrixState(t).srv.Routes() {
		rows[matrixRouteKey(r)] = true
	}
	inTable := map[string]bool{}
	for _, l := range lines {
		inTable[l.Route] = true
		if !rows[l.Route] {
			t.Errorf("%s is in the table but not in the Go route table", l.Route)
		}
	}
	for k := range rows {
		if !inTable[k] {
			t.Errorf("%s is not in %s: regenerate it", k, matrixTable)
		}
	}

	for _, state := range matrixStates {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			m := newMatrixState(t)
			for _, l := range lines {
				if l.State != state {
					continue
				}
				method, _, _ := strings.Cut(l.Route, " ")
				cl, token := m.prepare(state, method != http.MethodGet)
				before := strings.Count(m.a.Logs(), matrixNotPortedLog)
				r := matrixSend(cl, method, l.Path, token)
				notPorted := r.Code == http.StatusInternalServerError && strings.Count(m.a.Logs(), matrixNotPortedLog) == before+1
				if l.Phase > goPhase && notPorted {
					continue
				}
				// A handler of the phase in progress may be ported before
				// GO_PHASE reaches it; it must then answer as the line says.
				// Planned difference 1, as parity's matrixGoDifference: the
				// authenticator needs no add-on, so its setup page asks for
				// the password where PHP answers 404.
				if l.Route == "GET /settings/two-factor/authenticator/setup" && l.Status == http.StatusNotFound {
					l.Status, l.Location = http.StatusFound, "/settings"
				}
				got := matrixLine{Status: r.Code, Location: matrixLocation(r.Header), Cookies: matrixCookies(r.Header)}
				if got.Status != l.Status || got.Location != l.Location || got.Cookies != l.Cookies {
					t.Errorf("%s %s\n got: %d %q %q\nwant: %d %q %q", state, l.Route,
						got.Status, got.Location, got.Cookies, l.Status, l.Location, l.Cookies)
				}
			}
			cl, token := m.prepare(state, true)
			if r := matrixSend(cl, http.MethodPost, "/settings/screenshots/uninstall", token); r.Code != http.StatusNotFound {
				t.Errorf("%s POST /settings/screenshots/uninstall: got %d, want 404 (planned difference 2)", state, r.Code)
			}
		})
	}
}

// matrixDomainTables are the tables a safe request must not write, read
// from the schema so a table added later is covered: every table but
// sessions, kv (the cache and the throttles) and schema_versions, with the
// search index's tables and sqlite_sequence (an insert later deleted still
// moves it).
func matrixDomainTables(t *testing.T, a *testkit.App) []string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(),
		`SELECT name FROM sqlite_master WHERE type = 'table'
		   AND name NOT IN ('sessions', 'kv', 'schema_versions')
		   AND (name NOT LIKE 'sqlite\_%' ESCAPE '\' OR name = 'sqlite_sequence')
		 ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"users", "two_factor_remembered_devices", "user_invites", "memories", "sqlite_sequence"} {
		if !slices.Contains(out, want) {
			t.Fatalf("the domain tables %q lack %s", out, want)
		}
	}
	return out
}

// matrixSnapshot is every row of tables, as text, sorted per table; the
// columns named in skip (table.column) are left out.
func matrixSnapshot(t *testing.T, a *testkit.App, tables []string, skip ...string) map[string][]string {
	t.Helper()
	ctx := context.Background()
	out := map[string][]string{}
	for _, table := range tables {
		rows, err := a.Store.Read().QueryContext(ctx, "SELECT * FROM "+table)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			var b strings.Builder
			for i, c := range cols {
				if slices.Contains(skip, table+"."+c) {
					continue
				}
				if v, ok := vals[i].([]byte); ok {
					vals[i] = string(v)
				}
				fmt.Fprintf(&b, "%s=%v;", c, vals[i])
			}
			out[table] = append(out[table], b.String())
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		sort.Strings(out[table])
	}
	return out
}

// TestMatrix_GETHasNoSideEffects: a GET or HEAD on any row, in any state,
// writes no domain row and sends no mail (architecture 6). The two
// exceptions are PHP's: the challenge page issues and mails a code (D16),
// and a remembered device's use moves its last_used_at (5.4).
func TestMatrix_GETHasNoSideEffects(t *testing.T) {
	paths := map[string]string{}
	for _, l := range matrixRead(t) {
		paths[l.Route] = l.Path
	}
	var gets []string
	for _, r := range newMatrixState(t).srv.Routes() {
		if r.Method != http.MethodGet {
			continue
		}
		p, ok := paths[matrixRouteKey(r)]
		if !ok {
			t.Fatalf("%s has no path in %s", matrixRouteKey(r), matrixTable)
		}
		gets = append(gets, p)
	}
	for _, state := range append(slices.Clone(matrixStates), "device") {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			m := newMatrixState(t)
			tables := matrixDomainTables(t, m.a)
			for _, path := range gets {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					cl, _ := m.prepare(state, false)
					var skip []string
					if state == "device" {
						skip = []string{"two_factor_remembered_devices.last_used_at", "two_factor_remembered_devices.updated_at"}
					}
					before, mails := matrixSnapshot(t, m.a, tables, skip...), len(m.a.Mail().Sent())
					matrixSend(cl, method, path, "")
					after := matrixSnapshot(t, m.a, tables, skip...)
					for _, table := range tables {
						if !slices.Equal(before[table], after[table]) {
							t.Errorf("%s %s %s wrote %s:\nbefore %q\n after %q", state, method, path, table, before[table], after[table])
						}
					}
					sent := len(m.a.Mail().Sent()) - mails
					codeMail := (state == "pending" || state == "device") && path == "/two-factor/challenge"
					if sent > 1 || (sent == 1 && !codeMail) {
						t.Errorf("%s %s %s sent %d mails", state, method, path, sent)
					}
				}
			}
		})
	}
}
