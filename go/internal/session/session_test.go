package session_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
	"github.com/diegovogel/klog/internal/validate"
)

const lifetime = 120 * time.Minute

var start = testkit.Start

// openDB is a migrated database (testkit's app, whose clock and random
// source these tests do not use: each store gets its own).
func openDB(t *testing.T) *store.DB { return testkit.New(t).Store }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type fixture struct {
	t     *testing.T
	db    *store.DB
	clock *clock
	st    *session.Store
}

func newFixture(t *testing.T, secure session.CookieSecure) *fixture {
	db := openDB(t)
	c := &clock{t: start}
	st := session.NewStore(db, session.Options{
		Lifetime: lifetime, Secure: secure, Now: c.Now, Rand: rand.NewChaCha8([32]byte{1, 2, 3}),
	})
	return &fixture{t: t, db: db, clock: c, st: st}
}

// request is one request: load the session from cookie (empty for none),
// let fn work on it, commit, and return the session and the cookie set.
func (f *fixture) request(cookie string, https bool, fn func(s *session.Session)) (*session.Session, *http.Cookie) {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: session.CookieName, Value: cookie})
	}
	s, err := f.st.Load(context.Background(), r)
	if err != nil {
		f.t.Fatal(err)
	}
	if fn != nil {
		fn(s)
	}
	w := httptest.NewRecorder()
	if err := f.st.Commit(context.Background(), w, s, https); err != nil {
		f.t.Fatal(err)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != session.CookieName {
		f.t.Fatalf("cookies %v", cookies)
	}
	return s, cookies[0]
}

func (f *fixture) row(id string) (store.SessionRow, bool) {
	f.t.Helper()
	h := hash(id)
	r, ok, err := store.SessionByHash(context.Background(), f.db.Read(), h)
	if err != nil {
		f.t.Fatal(err)
	}
	return r, ok
}

// str reads a string value through get (Get or Flashed).
func str(t *testing.T, get func(string) (json.RawMessage, bool), key string) string {
	t.Helper()
	raw, ok := get(key)
	if !ok {
		return "<absent>"
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSession_TokenAndIDFormat(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seen := map[string]bool{}
	for range 20 {
		s, c := f.request("", false, nil)
		if !regexp.MustCompile(`^[A-Za-z0-9]{40}$`).MatchString(s.Token()) {
			t.Fatalf("token %q", s.Token())
		}
		if !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(c.Value) || c.Value != s.ID() {
			t.Fatalf("cookie value %q, ID %q", c.Value, s.ID())
		}
		if seen[s.Token()] || seen[c.Value] {
			t.Fatal("a token or ID repeated")
		}
		seen[s.Token()], seen[c.Value] = true, true
	}
}

func TestSession_NewGuestSessionIsInsertedAndReloaded(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	s1, c := f.request("", false, nil)
	row, ok := f.row(c.Value)
	if !ok || row.UserID.Valid || row.AuthEpoch != 0 || row.TwoFactorOK || row.CSRFToken != s1.Token() ||
		row.CreatedAt != start.Unix() || row.LastSeenAt != start.Unix() {
		t.Fatalf("row %+v, %v", row, ok)
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != int(lifetime/time.Second) ||
		!c.Expires.Equal(start.Add(lifetime)) || c.Secure {
		t.Fatalf("cookie %+v", c)
	}
	s2, c2 := f.request(c.Value, false, nil)
	if c2.Value != c.Value || s2.Token() != s1.Token() || s2.UserID != 0 {
		t.Fatalf("reloaded %q %q", c2.Value, s2.Token())
	}
	// An unknown cookie gives a fresh session, never the client's ID.
	s3, c3 := f.request("unknown-value", false, nil)
	if c3.Value == "unknown-value" || s3.Token() == s1.Token() {
		t.Fatal("an unknown cookie was adopted")
	}
}

// TestSession_ExpiredGivesFresh: DatabaseSessionHandler::expired is
// last_activity < now - lifetime, so a session last seen exactly one
// lifetime ago still loads and one a second older does not.
func TestSession_ExpiredGivesFresh(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, func(s *session.Session) { _ = s.Put("k", "v") })
	f.clock.Advance(lifetime)
	s, c2 := f.request(c.Value, false, nil)
	if c2.Value != c.Value || str(t, s.Get, "k") != "v" {
		t.Fatal("a session last seen one lifetime ago was dropped")
	}
	f.clock.Advance(lifetime + time.Second)
	s, c3 := f.request(c.Value, false, nil)
	if c3.Value == c.Value {
		t.Fatal("an expired session was loaded")
	}
	if _, ok := s.Get("k"); ok {
		t.Fatal("an expired session's data was kept")
	}
}

// The lifetime counts from the last request, not from the session's start.
func TestSession_ActivityKeepsItAlive(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, func(s *session.Session) { _ = s.Put("k", "v") })
	for request := range 3 {
		f.clock.Advance(lifetime - time.Minute)
		s, c2 := f.request(c.Value, false, nil)
		if c2.Value != c.Value || str(t, s.Get, "k") != "v" {
			t.Fatalf("request %d: a session in use was dropped", request+1)
		}
	}
}

func TestSession_FlashGenerations(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, func(s *session.Session) {
		if err := s.Flash("status", "saved"); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Flashed("status"); ok {
			t.Error("a flash is readable through Flashed in its own request")
		}
		if got := str(t, s.Get, "status"); got != "saved" {
			t.Errorf("Get in the same request = %q", got)
		}
	})
	f.request(c.Value, false, func(s *session.Session) {
		if got := str(t, s.Flashed, "status"); got != "saved" {
			t.Errorf("next request: %q", got)
		}
		if err := s.Now("now", "only here"); err != nil {
			t.Fatal(err)
		}
		if got := str(t, s.Flashed, "now"); got != "only here" {
			t.Errorf("Now: %q", got)
		}
	})
	f.request(c.Value, false, func(s *session.Session) {
		for _, k := range []string{"status", "now"} {
			if _, ok := s.Get(k); ok {
				t.Errorf("%s lived past one request", k)
			}
		}
		_ = s.Flash("a", "1")
		_ = s.Flash("b", "2")
	})
	// Reflash keeps everything, Keep keeps what it names.
	f.request(c.Value, false, func(s *session.Session) { s.Reflash() })
	f.request(c.Value, false, func(s *session.Session) {
		if _, ok := s.Flashed("a"); !ok {
			t.Error("Reflash lost a")
		}
		s.Keep("b")
	})
	f.request(c.Value, false, func(s *session.Session) {
		if _, ok := s.Get("a"); ok {
			t.Error("a outlived Keep(b)")
		}
		if _, ok := s.Flashed("b"); !ok {
			t.Error("Keep lost b")
		}
	})
}

func TestSession_PutPullForget(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, func(s *session.Session) {
		_ = s.Put("a", map[string]int{"n": 1})
		_ = s.Put("b", "x")
	})
	f.request(c.Value, false, func(s *session.Session) {
		if v, ok := s.Pull("a"); !ok || string(v) != `{"n":1}` {
			t.Errorf("Pull = %s, %v", v, ok)
		}
		s.Forget("b")
	})
	f.request(c.Value, false, func(s *session.Session) {
		if _, ok := s.Get("a"); ok {
			t.Error("Pull kept a")
		}
		if _, ok := s.Get("b"); ok {
			t.Error("Forget kept b")
		}
	})
}

func TestSession_OldInputAndErrorBagsRoundTrip(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	in, err := validate.ParseForm([]byte("email=a%40example.com&tags%5B%5D=x&tags%5B%5D=y&n%5Bb%5D=2"), validate.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	var def, account validate.Errors
	def.Add("email", "The email field must be a valid email address.")
	def.Add("email", "Second.")
	def.Add("password", "The password field is required.")
	account.Add("name", "The name field is required.")
	_, c := f.request("", false, func(s *session.Session) {
		s.FlashInput(in)
		s.FlashErrors("default", def)
	})
	f.request(c.Value, false, func(s *session.Session) {
		equalJSON(t, "old input", s.OldInput(), in)
		equalJSON(t, "default bag", s.Errors("default"), def)
		if !s.Errors("account").Empty() {
			t.Error("an empty bag is not empty")
		}
		// withErrors merges into the ViewErrorBag the previous request left.
		s.FlashErrors("account", account)
		equalJSON(t, "default bag kept", s.Errors("default"), def)
	})
	f.request(c.Value, false, func(s *session.Session) {
		equalJSON(t, "account bag", s.Errors("account"), account)
		equalJSON(t, "default bag", s.Errors("default"), def)
		if old := s.OldInput(); old.Len() != 0 {
			t.Error("old input lived past one request")
		}
	})
	f.request(c.Value, false, func(s *session.Session) {
		if !s.Errors("default").Empty() || !s.Errors("account").Empty() {
			t.Error("errors lived past one request")
		}
	})
}

func equalJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(g) != string(w) {
		t.Errorf("%s: %s, want %s", what, g, w)
	}
}

func TestSession_PreviousAndIntendedURL(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, func(s *session.Session) {
		if s.PreviousURL() != "" || s.IntendedURL() != "" {
			t.Error("a fresh session has URLs")
		}
		s.SetPreviousURL("/login?x=1")
		s.SetIntendedURL("/settings")
	})
	f.request(c.Value, false, func(s *session.Session) {
		if s.PreviousURL() != "/login?x=1" || s.IntendedURL() != "/settings" {
			t.Errorf("URLs %q %q", s.PreviousURL(), s.IntendedURL())
		}
		if got := s.PullIntendedURL(); got != "/settings" {
			t.Errorf("PullIntendedURL = %q", got)
		}
	})
	f.request(c.Value, false, func(s *session.Session) {
		if s.IntendedURL() != "" || s.PreviousURL() != "/login?x=1" {
			t.Errorf("URLs %q %q", s.PreviousURL(), s.IntendedURL())
		}
	})
}

func TestSession_LoginRotatesIDAndToken(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 3)
	old, c := f.request("", false, func(s *session.Session) { _ = s.Put("keep", "me") })
	oldToken := old.Token()

	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.AddCookie(c)
	s, err := f.st.Load(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	s.TwoFactorOK = true
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 3, 7) }); err != nil {
		t.Fatal(err)
	}
	if s.ID() == c.Value || s.Token() == oldToken || s.UserID != 3 || s.AuthEpoch != 7 || s.TwoFactorOK {
		t.Fatalf("after login: id %q token %q user %d epoch %d 2fa %v", s.ID(), s.Token(), s.UserID, s.AuthEpoch, s.TwoFactorOK)
	}
	if _, ok := f.row(c.Value); ok {
		t.Fatal("the old row survived the login")
	}
	row, ok := f.row(s.ID())
	if !ok || row.UserID.V != 3 || row.AuthEpoch != 7 || row.CSRFToken != s.Token() {
		t.Fatalf("new row %+v, %v", row, ok)
	}
	w := httptest.NewRecorder()
	if err := f.st.Commit(context.Background(), w, s, false); err != nil {
		t.Fatal(err)
	}
	s2, _ := f.request(s.ID(), false, nil)
	if s2.UserID != 3 || s2.AuthEpoch != 7 || str(t, s2.Get, "keep") != "me" {
		t.Fatalf("reloaded user %d epoch %d", s2.UserID, s2.AuthEpoch)
	}
}

func seedUser(t *testing.T, db *store.DB, id int64) {
	t.Helper()
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		return store.ImportUser(context.Background(), tx, store.User{ID: id, Name: "U", Email: "u" + strconv.FormatInt(id, 10) + "@example.com", Password: "x", Role: store.RoleMember})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSession_Invalidate(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, c := f.request("", false, nil)
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 0) }); err != nil {
		t.Fatal(err)
	}
	loggedIn := s.ID()
	_ = s.Put("x", "y")
	oldToken := s.Token()
	if err := f.st.Invalidate(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if s.ID() == loggedIn || s.ID() == c.Value || s.Token() == oldToken || s.UserID != 0 || s.AuthEpoch != 0 {
		t.Fatalf("after Invalidate: %q %q %d", s.ID(), s.Token(), s.UserID)
	}
	if _, ok := s.Get("x"); ok {
		t.Fatal("Invalidate kept data")
	}
	if _, ok := f.row(loggedIn); ok {
		t.Fatal("Invalidate kept the old row")
	}
	w := httptest.NewRecorder()
	if err := f.st.Commit(context.Background(), w, s, false); err != nil {
		t.Fatal(err)
	}
	if row, ok := f.row(s.ID()); !ok || row.UserID.Valid {
		t.Fatalf("new row %+v, %v", row, ok)
	}

	// A fresh session never saved has no row to delete.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	fresh, err := f.st.Load(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Invalidate(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
}

func TestSession_RegenerateToken(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	s, c := f.request("", false, nil)
	old := s.Token()
	s2, _ := f.request(c.Value, false, func(s *session.Session) { f.st.RegenerateToken(s) })
	if s2.Token() == old || len(s2.Token()) != 40 {
		t.Fatalf("token %q", s2.Token())
	}
	s3, _ := f.request(c.Value, false, nil)
	if s3.Token() != s2.Token() {
		t.Fatal("the regenerated token was not saved")
	}
}

// TestSession_SecureCookieFollowsSetting: klog_session, klog_remember and
// two_factor_remember are Secure by KLOG_SESSION_SECURE_COOKIE (unset
// follows the request's scheme), and all three are HttpOnly, SameSite=Lax,
// Path=/ and carry no Domain, as Laravel's CookieJar defaults from
// config/session.php.
func TestSession_SecureCookieFollowsSetting(t *testing.T) {
	for _, c := range []struct {
		name   string
		secure session.CookieSecure
		https  bool
		want   bool
	}{
		{"unset, https", session.SecureAuto, true, true},
		{"unset, http", session.SecureAuto, false, false},
		{"true, http", session.SecureAlways, false, true},
		{"true, https", session.SecureAlways, true, true},
		{"false, https", session.SecureNever, true, false},
		{"false, http", session.SecureNever, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, c.secure)
			_, sessionCookie := f.request("", c.https, nil)
			for _, ck := range []*http.Cookie{
				sessionCookie,
				f.st.NewCookie("klog_remember", "1|mac", 400*24*time.Hour, c.https),
				f.st.NewCookie("two_factor_remember", "token", 30*24*time.Hour, c.https),
				f.st.ForgetCookie("klog_remember", c.https),
				f.st.ForgetCookie("two_factor_remember", c.https),
			} {
				if ck.Secure != c.want {
					t.Errorf("%s: Secure = %v, want %v", ck.Name, ck.Secure, c.want)
				}
				if !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/" || ck.Domain != "" {
					t.Errorf("%s: attributes %+v", ck.Name, ck)
				}
			}
		})
	}
}

// TestSession_NewCookieExpiresAfterMaxAge: a cookie set for maxAge carries
// it as Max-Age and as an Expires that far from now, as Symfony writes it.
func TestSession_NewCookieExpiresAfterMaxAge(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	const days = 30
	ck := f.st.NewCookie("two_factor_remember", "abc", days*24*time.Hour, false)
	if ck.Name != "two_factor_remember" || ck.Value != "abc" || ck.MaxAge != days*86400 || !ck.Expires.Equal(start.Add(days*24*time.Hour)) {
		t.Fatalf("cookie %+v", ck)
	}
	line := ck.String()
	for _, want := range []string{"Max-Age=2592000", "Expires=Sat, 14 Feb 2026 12:00:00 GMT", "HttpOnly", "SameSite=Lax", "Path=/"} {
		if !regexp.MustCompile(regexp.QuoteMeta(want)).MatchString(line) {
			t.Errorf("Set-Cookie %q lacks %q", line, want)
		}
	}
}

// TestSession_NewCookieZeroMaxAgeLastsTheBrowserSession: CookieJar::make
// with 0 minutes writes no expiry at all, so the browser keeps the cookie
// until it closes; an Expires of now would delete it at once.
func TestSession_NewCookieZeroMaxAgeLastsTheBrowserSession(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	line := f.st.NewCookie("two_factor_remember", "abc", 0, false).String()
	if strings.Contains(line, "Expires=") || strings.Contains(line, "Max-Age=") {
		t.Fatalf("Set-Cookie %q has an expiry", line)
	}
	if line = f.st.NewCookie("two_factor_remember", "abc", -24*time.Hour, false).String(); !strings.Contains(line, "Max-Age=0") {
		t.Errorf("a negative maxAge: Set-Cookie %q lacks Max-Age=0", line)
	}
}

// TestSession_ForgetCookieExpires: cookie()->forget is Symfony's cleared
// cookie, "name=deleted" with an Expires a year and a second ago and
// Max-Age=0, and a client that held the cookie drops it.
func TestSession_ForgetCookieExpires(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	ck := f.st.ForgetCookie("klog_remember", false)
	if ck.Value != "deleted" || !ck.Expires.Equal(start.Add(-31536001*time.Second)) {
		t.Fatalf("cookie %+v", ck)
	}
	line := ck.String()
	for _, want := range []string{"klog_remember=deleted", "Max-Age=0", "Expires=Wed, 15 Jan 2025 11:59:59 GMT"} {
		if !regexp.MustCompile(regexp.QuoteMeta(want)).MatchString(line) {
			t.Errorf("Set-Cookie %q lacks %q", line, want)
		}
	}
	w := httptest.NewRecorder()
	http.SetCookie(w, ck)
	got := w.Result().Cookies()
	if len(got) != 1 || got[0].MaxAge >= 0 {
		t.Fatalf("a client reads %+v; want a cookie to delete (MaxAge < 0)", got)
	}
}

// TestSession_MoveEpoch: MoveEpoch writes the new auth_epoch inside the
// caller's Write, at once (no Commit), and only on this session's row; a
// failed Write leaves the row as it was, and a row not at epoch-1 is
// ErrEpochMoved and does not move.
func TestSession_MoveEpoch(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, _ := f.request("", false, nil)
	other, _ := f.request("", false, nil)
	login := func(sess *session.Session) {
		if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, sess, 1, 0) }); err != nil {
			t.Fatal(err)
		}
	}
	login(s)
	login(other)

	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.MoveEpoch(tx, s, 1) }); err != nil {
		t.Fatal(err)
	}
	if s.AuthEpoch != 1 {
		t.Fatalf("in-memory epoch %d, want 1", s.AuthEpoch)
	}
	if row, ok := f.row(s.ID()); !ok || row.AuthEpoch != 1 || row.UserID.V != 1 {
		t.Fatalf("moved row %+v, %v", row, ok)
	}
	if row, ok := f.row(other.ID()); !ok || row.AuthEpoch != 0 {
		t.Fatalf("another session moved too: %+v, %v", row, ok)
	}
	reloaded, err := f.st.Load(context.Background(), cookieRequest(s.ID()))
	if err != nil || reloaded.AuthEpoch != 1 {
		t.Fatalf("reloaded epoch %d, %v", reloaded.AuthEpoch, err)
	}

	boom := errors.New("rolled back")
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		if err := f.st.MoveEpoch(tx, s, 2); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("Write: %v", err)
	}
	if row, _ := f.row(s.ID()); row.AuthEpoch != 1 {
		t.Fatalf("a rolled-back move left epoch %d", row.AuthEpoch)
	}

	// other is at 0: a move to 2 skips an epoch, so a revocation it never
	// survived made it stale.
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.MoveEpoch(tx, other, 2) }); !errors.Is(err, session.ErrEpochMoved) {
		t.Fatalf("a move from two epochs back: %v, want ErrEpochMoved", err)
	}
	if row, _ := f.row(other.ID()); row.AuthEpoch != 0 || other.AuthEpoch != 0 {
		t.Fatalf("a refused move left epoch %d (in memory %d)", row.AuthEpoch, other.AuthEpoch)
	}

	// The row must be the user's whose epoch moved: a session that says
	// user 2 in memory while its row is user 1's does not move.
	seedUser(t, f.db, 2)
	other.UserID = 2
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.MoveEpoch(tx, other, 1) }); !errors.Is(err, session.ErrEpochMoved) {
		t.Fatalf("a move of another user's row: %v, want ErrEpochMoved", err)
	}
	if row, _ := f.row(other.ID()); row.AuthEpoch != 0 {
		t.Fatalf("another user's row moved to epoch %d", row.AuthEpoch)
	}
}

// TestSession_SaveKeepsRevokedEpoch: a save never writes user_id or
// auth_epoch, so a request that loaded the session before a revocation
// moved its epoch cannot put the old value back (architecture 5.2).
func TestSession_SaveKeepsRevokedEpoch(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, _ := f.request("", false, nil)
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 2) }); err != nil {
		t.Fatal(err)
	}
	slow, err := f.st.Load(context.Background(), cookieRequest(s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE sessions SET auth_epoch = 5, user_id = NULL`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Commit(context.Background(), httptest.NewRecorder(), slow, false); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.row(s.ID()); row.AuthEpoch != 5 || row.UserID.Valid {
		t.Fatalf("the save wrote the old epoch or user: %+v", row)
	}
}

// TestSession_LogoutRaceDoesNotResurrect: a slow request on a session that
// was logged out meanwhile does not bring its row back.
func TestSession_LogoutRaceDoesNotResurrect(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, nil)
	slow, err := f.st.Load(context.Background(), cookieRequest(c.Value))
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.st.Load(context.Background(), cookieRequest(c.Value))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Invalidate(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Commit(context.Background(), httptest.NewRecorder(), slow, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.row(c.Value); ok {
		t.Fatal("the logged-out session's row came back")
	}
}

// TestSession_Migrate: a new ID for the same session: the token, the data,
// the user, the epoch and the two-factor pass go with it, and the old ID is
// worth nothing.
func TestSession_Migrate(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, _ := f.request("", false, nil)
	login := func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 3) }
	if err := f.db.Write(ctx, login); err != nil {
		t.Fatal(err)
	}
	loaded, err := f.st.Load(ctx, cookieRequest(s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	// Passed by another request after this one loaded: the pass stays.
	f.request(s.ID(), false, func(s *session.Session) { s.TwoFactorOK = true })
	f.clock.Advance(time.Minute)
	_ = loaded.Put("kept", "value")
	oldID, token, binding := loaded.ID(), loaded.Token(), loaded.Binding()
	before, _ := f.row(oldID)
	if binding != token {
		t.Fatalf("binding %q, want the token", binding)
	}

	if err := f.db.Write(ctx, func(tx *store.Tx) error { return f.st.Migrate(tx, loaded) }); err != nil {
		t.Fatal(err)
	}
	if loaded.ID() == oldID || loaded.Token() != token || loaded.Binding() != binding {
		t.Fatalf("after Migrate: id changed %v, token kept %v, binding kept %v",
			loaded.ID() != oldID, loaded.Token() == token, loaded.Binding() == binding)
	}
	if _, ok := f.row(oldID); ok {
		t.Fatal("the old row is still there")
	}
	after, ok := f.row(loaded.ID())
	if !ok || after.UserID.V != 1 || after.AuthEpoch != 3 || !after.TwoFactorOK || after.CSRFToken != token ||
		after.CreatedAt != before.CreatedAt || after.LastSeenAt != f.clock.Now().Unix() || !strings.Contains(after.Data, `"kept"`) {
		t.Fatalf("new row %+v, %v (old %+v)", after, ok, before)
	}
	w := httptest.NewRecorder()
	if err := f.st.Commit(ctx, w, loaded, false); err != nil {
		t.Fatal(err)
	}
	if got := w.Result().Cookies(); len(got) != 1 || got[0].Value != loaded.ID() {
		t.Fatalf("Commit sends %v", got)
	}
}

// TestSession_MigrateTwice: two requests of one browser (a double submit)
// make one session, not two: the second finds the row gone and writes
// nothing, when it saves included.
func TestSession_MigrateTwice(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, _ := f.request("", false, nil)
	if err := f.db.Write(ctx, func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 0) }); err != nil {
		t.Fatal(err)
	}
	load := func() *session.Session {
		t.Helper()
		sess, err := f.st.Load(ctx, cookieRequest(s.ID()))
		if err != nil {
			t.Fatal(err)
		}
		return sess
	}
	first, second := load(), load()
	if err := f.db.Write(ctx, func(tx *store.Tx) error { return f.st.Migrate(tx, first) }); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(tx *store.Tx) error{
		"Migrate":   func(tx *store.Tx) error { return f.st.Migrate(tx, second) },
		"MoveEpoch": func(tx *store.Tx) error { return f.st.MoveEpoch(tx, second, 1) },
	} {
		if err := f.db.Write(ctx, change); !errors.Is(err, session.ErrGone) {
			t.Fatalf("%s of a renewed session: %v, want ErrGone", name, err)
		}
	}
	if err := f.st.Commit(ctx, httptest.NewRecorder(), second, false); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := f.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE user_id = 1`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.row(first.ID()); !ok || rows != 1 {
		t.Fatalf("%d sessions of the user, the renewed one stored %v", rows, ok)
	}
}

func TestSession_LastSeenEveryRequest(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, nil)
	for i := 1; i <= 3; i++ {
		f.clock.Advance(time.Minute)
		s, _ := f.request(c.Value, false, nil)
		row, _ := f.row(c.Value)
		want := start.Add(time.Duration(i) * time.Minute)
		if row.LastSeenAt != want.Unix() || !s.LastSeenAt.Equal(want) || row.CreatedAt != start.Unix() {
			t.Fatalf("request %d: row %+v, session %v", i, row, s.LastSeenAt)
		}
	}
}

func TestSession_UndecodableDataStartsEmpty(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, func(s *session.Session) { _ = s.Put("a", "b") })
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE sessions SET data = 'not json', csrf_token = ''`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s, c2 := f.request(c.Value, false, nil)
	if c2.Value != c.Value {
		t.Fatal("the session was replaced")
	}
	if _, ok := s.Get("a"); ok {
		t.Fatal("data survived")
	}
	if len(s.Token()) != 40 {
		t.Fatalf("a session without a token got %q (Store::start regenerates it)", s.Token())
	}
}

// Data that decodes only in part starts empty too: half a session must not
// pass for one.
func TestSession_PartlyDecodableDataStartsEmpty(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	_, c := f.request("", false, nil)
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE sessions SET data = '{"attrs":{"a":"b"},"flash_new":5}'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := f.request(c.Value, false, nil)
	if _, ok := s.Get("a"); ok {
		t.Fatal("half of the data survived")
	}
}

// A login writes the new row with what this request flashed, before Commit
// ages it: a request that dies after the login loses no message.
func TestSession_LoginRowHoldsTheFlash(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, _ := f.request("", false, nil)
	if err := s.Flash("success", "Done"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 1) }); err != nil {
		t.Fatal(err)
	}
	row, ok := f.row(s.ID())
	if !ok || !strings.Contains(row.Data, `"flash_new":["success"]`) {
		t.Fatalf("the row holds %q, %v", row.Data, ok)
	}
}

// A second bag of the same name replaces the first, also when it is the
// only one (ViewErrorBag::put).
func TestSession_FlashErrorsReplacesTheBag(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	f.request("", false, func(s *session.Session) {
		var first, second validate.Errors
		first.Add("a", "first")
		second.Add("b", "second")
		s.FlashErrors("default", first)
		s.FlashErrors("default", second)
		equalJSON(t, "bag", s.Errors("default"), second)
	})
}

func hash(id string) []byte {
	h := sha256.Sum256([]byte(id))
	return h[:]
}

func cookieRequest(value string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: value})
	return r
}

// failingReader gives n bytes, then fails.
type failingReader struct{ n int }

func (r *failingReader) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, errors.New("no randomness")
	}
	k := min(len(p), r.n)
	for i := range k {
		p[i] = 'a'
	}
	r.n -= k
	return k, nil
}

func TestSession_RandomSourceFailures(t *testing.T) {
	db := openDB(t)
	seedUser(t, db, 1)
	c := &clock{t: start}
	for _, n := range []int{0, 32} { // fails on the id, then on the token
		st := session.NewStore(db, session.Options{Lifetime: lifetime, Now: c.Now, Rand: &failingReader{n: n}})
		if _, err := st.Load(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil)); err == nil {
			t.Fatalf("Load with %d random bytes did not fail", n)
		}
	}

	r := &failingReader{n: 1 << 20}
	st := session.NewStore(db, session.Options{Lifetime: lifetime, Now: c.Now, Rand: r})
	s, err := st.Load(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(context.Background(), httptest.NewRecorder(), s, false); err != nil {
		t.Fatal(err)
	}
	// A stored session without a token needs randomness to load.
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(context.Background(), `UPDATE sessions SET csrf_token = ''`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.n = 0
	if _, err := st.Load(context.Background(), cookieRequest(s.ID())); err == nil {
		t.Fatal("Load of a session without a token did not fail")
	}
	if err := db.Write(context.Background(), func(tx *store.Tx) error { return st.Login(tx, s, 1, 0) }); err == nil {
		t.Fatal("Login did not fail")
	}
	if err := st.Invalidate(context.Background(), s); err == nil {
		t.Fatal("Invalidate did not fail")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("RegenerateToken did not panic")
		}
	}()
	st.RegenerateToken(s)
}

func TestSession_StoreFailures(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	s, c := f.request("", false, nil)
	// A cancelled context fails every database call.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.st.Load(ctx, cookieRequest(c.Value)); err == nil {
		t.Fatal("Load did not fail")
	}
	if err := f.st.Commit(ctx, httptest.NewRecorder(), s, false); err == nil {
		t.Fatal("Commit did not fail")
	}
	if err := f.st.Invalidate(ctx, s); err == nil {
		t.Fatal("Invalidate did not fail")
	}
}

func TestSession_UnencodableValues(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	f.request("", false, func(s *session.Session) {
		bad := func() {}
		if s.Put("k", bad) == nil || s.Flash("k", bad) == nil || s.Now("k", bad) == nil {
			t.Error("a function value was accepted")
		}
		if _, ok := s.Get("k"); ok {
			t.Error("a failed Put stored a value")
		}
	})
}

func TestSession_CorruptStoredValues(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	f.request("", false, func(s *session.Session) {
		_ = s.Put("errors", "not a bag list")
		_ = s.Put("_old_input", 5)
		_ = s.Put("_previous.url", 7)
		if !s.Errors("default").Empty() {
			t.Error("a corrupt error bag read as errors")
		}
		if in := s.OldInput(); in.Len() != 0 {
			t.Error("corrupt old input read as input")
		}
		if s.PreviousURL() != "" {
			t.Error("a non-string previous URL read as a URL")
		}
		// FlashErrors starts over from a corrupt bag list.
		var e validate.Errors
		e.Add("a", "b")
		s.FlashErrors("default", e)
		equalJSON(t, "bag", s.Errors("default"), e)
	})
}

func TestSession_LoginOnAFreshSession(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, err := f.st.Load(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 3) }); err != nil {
		t.Fatal(err)
	}
	if row, ok := f.row(s.ID()); !ok || row.UserID.V != 1 || row.AuthEpoch != 3 {
		t.Fatalf("row %+v, %v", row, ok)
	}
	// A second login in the same request deletes the first one's row.
	first := s.ID()
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 4) }); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.row(first); ok {
		t.Fatal("the first login's row survived")
	}
}

// TestSession_LoginInsertFails: a Login whose new row cannot be inserted
// fails inside the caller's transaction. Two stores on one seed draw the
// same IDs, so the probe can take the ID the login will draw.
func TestSession_LoginInsertFails(t *testing.T) {
	db := openDB(t)
	seedUser(t, db, 1)
	c := &clock{t: start}
	newStore := func() *session.Store {
		return session.NewStore(db, session.Options{Lifetime: lifetime, Now: c.Now, Rand: rand.NewChaCha8([32]byte{9})})
	}
	a, probe := newStore(), newStore()
	s, err := a.Load(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		p, err := probe.Load(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		if err := probe.Commit(context.Background(), httptest.NewRecorder(), p, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Write(context.Background(), func(tx *store.Tx) error { return a.Login(tx, s, 1, 0) }); err == nil {
		t.Fatal("Login over an existing row did not fail")
	}
}

// TestSession_StaleSaveKeepsTwoFactorPass: a copy of the session loaded
// before the challenge passed, saved after the pass, does not clear it
// (D58). Only a login (a new row) or a logout (the row deleted) starts the
// session over without it.
func TestSession_StaleSaveKeepsTwoFactorPass(t *testing.T) {
	f := newFixture(t, session.SecureAuto)
	seedUser(t, f.db, 1)
	s, _ := f.request("", false, nil)
	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, s, 1, 1) }); err != nil {
		t.Fatal(err)
	}
	stale, err := f.st.Load(context.Background(), cookieRequest(s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	f.request(s.ID(), false, func(s *session.Session) { s.TwoFactorOK = true })
	_ = stale.Put("stale", "saved")
	if err := f.st.Commit(context.Background(), httptest.NewRecorder(), stale, false); err != nil {
		t.Fatal(err)
	}
	again, _ := f.request(s.ID(), false, nil)
	if !again.TwoFactorOK || str(t, again.Get, "stale") != "saved" {
		t.Fatalf("after the stale save: passed %v, data %q", again.TwoFactorOK, str(t, again.Get, "stale"))
	}

	if err := f.db.Write(context.Background(), func(tx *store.Tx) error { return f.st.Login(tx, again, 1, 1) }); err != nil {
		t.Fatal(err)
	}
	if row, ok := f.row(again.ID()); !ok || row.TwoFactorOK {
		t.Fatalf("a login kept the pass: %+v, %v", row, ok)
	}
}
