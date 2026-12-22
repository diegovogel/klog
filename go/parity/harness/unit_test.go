package harness

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/smtp"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

func TestCommand_Allowlist(t *testing.T) {
	for _, refused := range [][]string{
		{"key:generate"}, {"storage:link"}, {"config:cache"}, {"optimize"}, {"view:cache"}, {"route:cache"},
		{"clippings:install-screenshots"}, {"clippings:uninstall-screenshots"},
		{"2fa:install-authenticator"}, {"2fa:uninstall-authenticator"},
		{"queue:work", "--stop-when-empty"}, {"schedule:run"}, {"migrate:fresh"}, {"demo:reset"},
		{"search:reindex", "--env=local"}, {"search:reindex", "--env", "local"}, {},
	} {
		if err := checkCommand(refused); err == nil {
			t.Errorf("%v was allowed", refused)
		}
	}
	for _, ok := range [][]string{{"search:reindex"}, {"clippings:fetch-content", "--limit=0"}, {"user:change-role", "a@b.test", "admin"}} {
		if err := checkCommand(ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
}

func TestRoutePath(t *testing.T) {
	for in, want := range map[string]string{
		"/settings/screenshots/install":           "/settings/screenshots/install",
		"/settings/screenshots/install/":          "/settings/screenshots/install",
		"//settings//screenshots/install":         "/settings/screenshots/install",
		"/Settings/Screenshots/Install":           "/settings/screenshots/install",
		"/settings/screenshots/%69nstall":         "/settings/screenshots/install",
		"/index.php/settings/screenshots/install": "/settings/screenshots/install",
		"/":          "/",
		"/index.php": "/",
	} {
		if got := routePath(in); got != want {
			t.Errorf("routePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClient_RefusesRoutesThatShellOut(t *testing.T) {
	onSync := &Instance{Target: TargetPHP, BaseURL: "http://127.0.0.1:1", env: map[string]string{"QUEUE_CONNECTION": "sync"}}
	queued := &Instance{Target: TargetPHP, BaseURL: "http://127.0.0.1:1", env: map[string]string{"QUEUE_CONNECTION": "database"}}
	req := func(method, path string) *http.Request {
		r, err := http.NewRequest(method, "http://127.0.0.1:1"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	for _, path := range []string{"/settings/screenshots/install", "/settings/screenshots/uninstall/", "/index.php/settings/screenshots/%69nstall"} {
		for _, inst := range []*Instance{onSync, queued} {
			if err := inst.NewClient(t).refuse(req("POST", path)); err == nil {
				t.Errorf("POST %s was not refused (queue %s)", path, inst.env["QUEUE_CONNECTION"])
			}
		}
	}
	// The toggle queues the install job only when the queue is not sync.
	if err := onSync.NewClient(t).refuse(req("POST", "/settings/screenshots")); err != nil {
		t.Errorf("toggle on a sync queue: %v", err)
	}
	if err := queued.NewClient(t).refuse(req("POST", "/settings/screenshots")); err == nil {
		t.Error("toggle on a database queue was not refused")
	}
	// Opting in is possible only where nothing runs the queued job.
	c := queued.NewClient(t)
	c.AllowShellRoutes()
	if err := c.refuse(req("POST", "/settings/screenshots/install")); err != nil {
		t.Errorf("after opting in: %v", err)
	}
	if err := onSync.NewClient(t).refuse(req("GET", "/settings/screenshots/status")); err != nil {
		t.Errorf("status route: %v", err)
	}
}

func TestResponse_Location(t *testing.T) {
	base := "http://127.0.0.1:4000"
	for loc, want := range map[string]string{
		"http://127.0.0.1:4000":                "/",
		"http://127.0.0.1:4000/login":          "/login",
		"http://127.0.0.1:4000/search?q=a%20b": "/search?q=a%20b",
		"/two-factor/challenge":                "/two-factor/challenge",
		"http://127.0.0.1:4001/login":          "http://127.0.0.1:4001/login",
		"http://127.0.0.1/invites/abc?x=1":     "/invites/abc?x=1", // APP_URL, as Go mails it
		"https://127.0.0.1:4000/login":         "https://127.0.0.1:4000/login",
		"http://u@127.0.0.1:4000/login":        "http://u@127.0.0.1:4000/login",
		"https://example.com/x":                "https://example.com/x",
		"":                                     "",
	} {
		r := &Response{Header: http.Header{}, base: base}
		if loc != "" {
			r.Header.Set("Location", loc)
		}
		if got := r.Location(); got != want {
			t.Errorf("Location(%q) = %q, want %q", loc, got, want)
		}
	}
}

// PHP mails links with the request's port, Go with KLOG_URL's none: both
// lead to the same path.
func TestInstance_LocalPath(t *testing.T) {
	i := &Instance{BaseURL: "http://127.0.0.1:4000"}
	for _, raw := range []string{"http://127.0.0.1:4000/invites/t0k?sig=1", "http://127.0.0.1/invites/t0k?sig=1", "/invites/t0k?sig=1"} {
		if got, err := i.LocalPath(raw); err != nil || got != "/invites/t0k?sig=1" {
			t.Errorf("LocalPath(%q) = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:4001/x", "https://127.0.0.1/x", "http://localhost/x", "mailto:a@b.test"} {
		if got, err := i.LocalPath(raw); err == nil {
			t.Errorf("LocalPath(%q) = %q, want an error", raw, got)
		}
	}
}

func TestResponse_Text(t *testing.T) {
	r := &Response{Body: "<html><style>p{}</style><p>Sandwiches &amp; <b>sun</b>.</p>\n<script>alert(1)</script></html>"}
	if got := r.Text(); got != "Sandwiches & sun ." {
		t.Errorf("Text() = %q", got)
	}
}

func TestSink_ReceivesAndDecodes(t *testing.T) {
	s, err := StartSink()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	addr := fmt.Sprintf("127.0.0.1:%d", s.Port)
	msg := "From: Klog <klog@example.test>\r\n" +
		"To: ana@example.test\r\n" +
		"Subject: =?utf-8?Q?Klog_=E2=80=94_Your_verification_code?=\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/alternative; boundary=b1\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n" +
		"Your code is 123456.=\r\n.Line starting with a dot\r\n" +
		"--b1--\r\n"
	if err := smtp.SendMail(addr, nil, "klog@example.test", []string{"ana@example.test", "bea@example.test"}, []byte(msg)); err != nil {
		t.Fatal(err)
	}
	got, ok := s.WaitFor("BEA@example.test", time.Second)
	if !ok {
		t.Fatal("no message for bea")
	}
	if got.Subject != "Klog \u2014 Your verification code" {
		t.Errorf("subject %q", got.Subject)
	}
	if got.Body != "Your code is 123456..Line starting with a dot" {
		t.Errorf("body %q", got.Body)
	}
	if got.From != "klog@example.test" || len(got.To) != 2 {
		t.Errorf("envelope %q -> %v", got.From, got.To)
	}
	if _, ok := s.WaitFor("nobody@example.test", 0); ok {
		t.Error("found mail for an address that got none")
	}
	if s.Count() != 1 {
		t.Errorf("Count() = %d", s.Count())
	}
}

func TestSink_EveryWaiterWakes(t *testing.T) {
	s, err := StartSink()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var wg sync.WaitGroup
	results := make(chan bool, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok := s.WaitFor("ana@example.test", 5*time.Second)
			results <- ok
		}()
	}
	time.Sleep(50 * time.Millisecond)
	if err := smtp.SendMail(fmt.Sprintf("127.0.0.1:%d", s.Port), nil, "a@example.test", []string{"ana@example.test"},
		[]byte("Subject: hi\r\n\r\nbody\r\n")); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(results)
	for ok := range results {
		if !ok {
			t.Error("a waiter missed the message")
		}
	}
}

func TestLaravelCrypt_RoundTrip(t *testing.T) {
	key, err := newAppKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"", "x", "exactly sixteen!", `["$2y$04$abc"]`, strings.Repeat("ü", 100)} {
		enc, err := LaravelEncrypt(key, plain)
		if err != nil {
			t.Fatal(err)
		}
		got, err := LaravelDecrypt(key, enc)
		if err != nil || got != plain {
			t.Errorf("round trip of %q: %q, %v", plain, got, err)
		}
	}
	enc, _ := LaravelEncrypt(key, "secret")
	other, _ := newAppKey()
	if _, err := LaravelDecrypt(other, enc); err == nil {
		t.Error("decrypted with the wrong key")
	}
	if _, err := LaravelDecrypt("base64:short", enc); err == nil {
		t.Error("accepted a short key")
	}
}

// PHP's own Encrypter reads what LaravelEncrypt writes, and the other way
// round: this is the format of the 2FA columns the importer must read.
func TestLaravelCrypt_MatchesPHP(t *testing.T) {
	autoload := filepath.Join(phpCheckout(t), "vendor", "autoload.php")
	key, _ := newAppKey()
	enc, err := LaravelEncrypt(key, "from go")
	if err != nil {
		t.Fatal(err)
	}
	script := `require $argv[1];
$e = new Illuminate\Encryption\Encrypter(base64_decode(substr($argv[2], 7)), 'aes-256-cbc');
echo $e->decryptString($argv[3]), "\n", $e->encryptString('from php');`
	cmd := exec.Command(PHPBin(), "-r", script, "--", autoload, key, enc)
	cmd.Env = EnvList(InheritedEnv())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("php: %v\n%s", err, out)
	}
	first, second, _ := strings.Cut(string(out), "\n")
	if first != "from go" {
		t.Errorf("PHP decrypted %q", first)
	}
	if got, err := LaravelDecrypt(key, second); err != nil || got != "from php" {
		t.Errorf("Go decrypted PHP's payload as %q, %v", got, err)
	}
}

func TestLit(t *testing.T) {
	when := time.Date(2026, 1, 15, 12, 0, 5, 0, time.FixedZone("x", 3600))
	for _, c := range []struct {
		in   any
		want string
	}{
		{nil, "NULL"},
		{"it's", "'it''s'"},
		{"Café", "'Café'"},
		{"a\x00b", "CAST(X'610062' AS TEXT)"},
		{"a\r\nb", "CAST(X'610D0A62' AS TEXT)"},
		{42, "42"},
		{int64(7), "7"},
		{when, "'2026-01-15 11:00:05'"},
	} {
		got, err := lit(c.in)
		if err != nil || got != c.want {
			t.Errorf("lit(%#v) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
	if _, err := lit(1.5); err == nil {
		t.Error("accepted a float")
	}
}

func TestReadGoPhase(t *testing.T) {
	dir := t.TempDir()
	for content, want := range map[string]int{"2\n": 2, " 11 ": 11, "0": 0} {
		path := filepath.Join(dir, "GO_PHASE")
		os.WriteFile(path, []byte(content), 0o644)
		if got, err := ReadGoPhase(path); err != nil || got != want {
			t.Errorf("%q: %d, %v", content, got, err)
		}
	}
	for _, bad := range []string{"", "two", "-1", "2\n3"} {
		path := filepath.Join(dir, "GO_PHASE")
		os.WriteFile(path, []byte(bad), 0o644)
		if _, err := ReadGoPhase(path); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	// The checked-in file parses.
	if _, err := GoPhase(); err != nil {
		t.Fatal(err)
	}
}

func TestGoFrom_DeclaresThePhaseForSubtests(t *testing.T) {
	if _, err := declaredPhase(t); err == nil {
		t.Fatal("a test without GoFrom has a phase")
	}
	GoFrom(t, 2)
	t.Run("sub", func(t *testing.T) {
		if p, err := declaredPhase(t); err != nil || p != 2 {
			t.Errorf("subtest phase %d, %v", p, err)
		}
	})
}

// goTestWriter is a Go writer on a new database that the Go app's own store
// created, sealing with the harness's KLOG_SECRET.
func goTestWriter(t *testing.T) (*goWriter, *store.DB, *secret.Box) {
	t.Helper()
	if _, err := exec.LookPath("sqlite3"); err != nil && os.Getenv("KLOG_SQLITE3") == "" {
		t.Skip("no sqlite3")
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "klog.sqlite")
	db, err := store.Open(ctx, path, sqlite.Default, store.Options{Migrate: true, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	klogSecret := goEnv(goEnvSpec{dataDir: "/x", mailPort: 1})["KLOG_SECRET"]
	repo, err := RepoDir()
	if err != nil {
		t.Fatal(err)
	}
	w, err := newGoWriter(path, klogSecret, repo)
	if err != nil {
		t.Fatal(err)
	}
	key, err := secret.ParseKey(secret.New(klogSecret))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secret.NewBox(rand.Reader, key)
	if err != nil {
		t.Fatal(err)
	}
	return w, db, box
}

// phpVerifies is PHP's password_verify.
func phpVerifies(t *testing.T, password, hash string) bool {
	t.Helper()
	cmd := exec.Command(PHPBin(), "-r", `echo password_verify($argv[1], $argv[2]) ? "yes" : "no";`, "--", password, hash)
	cmd.Env = EnvList(InheritedEnv())
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("password_verify: %v", err)
	}
	return string(out) == "yes"
}

// The Go writer's rows are what the Go app reads: defaults, role, 2FA,
// deactivation and timestamps, through the app's own store.
func TestGoWriter_WritesUsers(t *testing.T) {
	w, db, _ := goTestWriter(t)
	ctx := context.Background()
	from := time.Now().UTC().Truncate(time.Second)
	plain, err := w.CreateUser(User{Email: "plain@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	full, err := w.CreateUser(User{Name: "Ana", Email: "ana@example.test", Password: "correct-horse", Role: "admin", TwoFactor: "email", Deactivated: true})
	if err != nil {
		t.Fatal(err)
	}
	to := time.Now().UTC()

	u, ok, err := store.UserByID(ctx, db.Read(), plain)
	if err != nil || !ok {
		t.Fatalf("user %d: %v %v", plain, ok, err)
	}
	if u.Name != "Test User" || u.Email != "plain@example.test" || u.Role != store.RoleMember || u.SessionEpoch != 0 ||
		u.TwoFactorMethod.Valid || u.TwoFactorConfirmedAt.Valid || u.TwoFactorRecoveryCodes.Valid || u.DeactivatedAt.Valid ||
		u.SessionInvalidatedAt.Valid || u.RememberToken.Valid || u.EmailVerifiedAt.Valid {
		t.Errorf("default user %+v", u)
	}
	if !strings.HasPrefix(u.Password, fmt.Sprintf("$2y$%02d$", BcryptCost)) || !phpVerifies(t, "password", u.Password) {
		t.Errorf("default password hash %q", u.Password)
	}

	a, ok, err := store.UserByID(ctx, db.Read(), full)
	if err != nil || !ok {
		t.Fatalf("user %d: %v %v", full, ok, err)
	}
	if a.Name != "Ana" || a.Role != store.RoleAdmin || a.TwoFactorMethod.V != "email" || !phpVerifies(t, "correct-horse", a.Password) {
		t.Errorf("full user %+v", a)
	}
	for name, v := range map[string]store.Text{"created_at": a.CreatedAt, "updated_at": a.UpdatedAt,
		"two_factor_confirmed_at": a.TwoFactorConfirmedAt, "deactivated_at": a.DeactivatedAt, "session_invalidated_at": a.SessionInvalidatedAt} {
		if !v.Valid {
			t.Errorf("%s is NULL", name)
		} else if err := stampWithin(v.V, from, to); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	if _, err := w.CreateUser(User{Email: "x@example.test", TwoFactor: "authenticator"}); err == nil {
		t.Error("a TOTP user was written without a secret")
	}
	if rows, err := w.Rows("SELECT email FROM users ORDER BY id"); err != nil || len(rows) != 2 || rows[1]["email"] != "ana@example.test" {
		t.Errorf("Rows = %v, %v", rows, err)
	}
	if out, err := w.Exec("SELECT count(*) FROM users;"); err != nil || out != "2" {
		t.Errorf("Exec = %q, %v", out, err)
	}
}

// A memory fixture on the Go target is a memory the Go app reads as its own:
// the row, the tags (an existing one found by its slug) and a search index
// row equal to the one the Go app computes. A value the form would change
// is refused, a trashed tag's slug included.
func TestGoWriter_WritesMemories(t *testing.T) {
	w, db, _ := goTestWriter(t)
	ctx := context.Background()
	uid, err := w.CreateUser(User{Email: "ana@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec("INSERT INTO tags (name, slug, created_at, updated_at) VALUES ('Sun', 'sun', '2026-01-01 00:00:00', '2026-01-01 00:00:00');"); err != nil {
		t.Fatal(err)
	}
	from := time.Now().UTC().Truncate(time.Second)
	day := time.Date(2026, 3, 4, 15, 0, 0, 0, time.UTC)
	id, err := w.CreateMemory(Memory{UserID: uid, Title: "Picnic", Content: "Sandwiches &amp; <strong>sun</strong>", Date: day,
		Tags: []Tag{{Name: "Outdoors", Slug: "outdoors"}, {Name: "Sun", Slug: "sun"}}})
	if err != nil {
		t.Fatal(err)
	}
	untitled, err := w.CreateMemory(Memory{UserID: uid})
	if err != nil {
		t.Fatal(err)
	}
	to := time.Now().UTC()

	m, ok, err := store.MemoryByIDWithTrashed(ctx, db.Read(), id)
	if err != nil || !ok {
		t.Fatalf("memory %d: %v %v", id, ok, err)
	}
	if m.UserID != uid || m.Title != store.NewText("Picnic") || m.Content != store.NewText("Sandwiches &amp; <strong>sun</strong>") ||
		m.MemoryDate != store.NewText("2026-03-04 00:00:00") || m.DeletedAt.Valid {
		t.Errorf("memory %+v", m)
	}
	for name, v := range map[string]store.Text{"created_at": m.CreatedAt, "updated_at": m.UpdatedAt} {
		if err := stampWithin(v.V, from, to); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	u, ok, err := store.MemoryByIDWithTrashed(ctx, db.Read(), untitled)
	if err != nil || !ok {
		t.Fatalf("memory %d: %v %v", untitled, ok, err)
	}
	// The writer reads its own now between from and to, so a run across
	// midnight UTC accepts either yesterday.
	yesterdays := []string{from.AddDate(0, 0, -1).Format(time.DateOnly) + " 00:00:00", to.AddDate(0, 0, -1).Format(time.DateOnly) + " 00:00:00"}
	if u.Title.Valid || u.Content.Valid || !slices.Contains(yesterdays, u.MemoryDate.V) {
		t.Errorf("untitled memory %+v, want NULL title and content, date one of %v", u, yesterdays)
	}
	if n, err := w.Exec("SELECT count(*) FROM tags WHERE slug = 'sun';"); err != nil || n != "1" {
		t.Errorf("%s sun tags (%v), want the existing one only", n, err)
	}
	tags, err := store.MemoryTagIDs(ctx, db.Read(), id)
	if err != nil || len(tags) != 2 {
		t.Errorf("tags of memory %d: %v %v", id, tags, err)
	}
	if err := store.CheckSearchIndex(ctx, db.Read()); err != nil {
		t.Errorf("the fixture's search rows differ from the Go app's: %v", err)
	}
	row, ok, err := store.SearchRowByID(ctx, db.Read(), id)
	if err != nil || !ok || row.Content.V != "Sandwiches & sun" || row.TagNames.V != "Sun Outdoors" {
		t.Errorf("search row %+v %v %v", row, ok, err)
	}

	if _, err := w.Exec("UPDATE tags SET deleted_at = '2026-01-02 00:00:00' WHERE slug = 'sun';"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CreateMemory(Memory{UserID: uid, Tags: []Tag{{Name: "Sun", Slug: "sun"}}}); err == nil || !strings.Contains(err.Error(), "trashed") {
		t.Errorf("a trashed tag's slug: %v", err)
	}
	if _, err := w.CreateMemory(Memory{UserID: uid, Content: "<script>x</script>"}); err == nil || !strings.Contains(err.Error(), "sanitizer") {
		t.Errorf("content the sanitizer changes: %v", err)
	}
	if _, err := w.CreateMemory(Memory{UserID: uid, Tags: []Tag{{Name: "Café", Slug: "café"}}}); err == nil || !strings.Contains(err.Error(), "slug") {
		t.Errorf("a wrong slug: %v", err)
	}
}

// Recovery codes are sealed as the Go app seals them: k1: with the AAD of
// the row's own id, holding the bcrypt hashes of the uppercased codes.
func TestGoWriter_RecoveryCodesOpenInGo(t *testing.T) {
	w, db, box := goTestWriter(t)
	ctx := context.Background()
	if _, err := w.CreateUser(User{Email: "first@example.test"}); err != nil {
		t.Fatal(err)
	}
	id, err := w.CreateUser(User{Email: "ana@example.test", TwoFactor: "email", RecoveryCodes: []string{"abcde-fghij", "KLMNO-PQRST"}})
	if err != nil {
		t.Fatal(err)
	}
	u, ok, err := store.UserByID(ctx, db.Read(), id)
	if err != nil || !ok || !u.TwoFactorRecoveryCodes.Valid {
		t.Fatalf("user %d: %v %v %+v", id, ok, err, u.TwoFactorRecoveryCodes)
	}
	sealed := u.TwoFactorRecoveryCodes.V
	if !strings.HasPrefix(sealed, "k1:") {
		t.Fatalf("recovery codes stored as %.20q", sealed)
	}
	plain, err := box.Open(sealed, "users.two_factor_recovery_codes:"+strconv.FormatInt(id, 10))
	if err != nil {
		t.Fatalf("the Go box cannot open the column: %v", err)
	}
	var hashes []string
	if err := json.Unmarshal(plain, &hashes); err != nil || len(hashes) != 2 {
		t.Fatalf("recovery codes %s: %v", plain, err)
	}
	for i, code := range []string{"ABCDE-FGHIJ", "KLMNO-PQRST"} {
		if !phpVerifies(t, code, hashes[i]) {
			t.Errorf("hash %d does not verify %s", i, code)
		}
	}
	if _, err := box.Open(sealed, "users.two_factor_recovery_codes:"+strconv.FormatInt(id-1, 10)); err == nil {
		t.Error("the column opens under another user's id")
	}
}

func TestGoEnv_SecretIs32Bytes(t *testing.T) {
	env := goEnv(goEnvSpec{dataDir: "/x", mailPort: 1})
	key, err := base64.StdEncoding.DecodeString(env["KLOG_SECRET"])
	if err != nil || len(key) != 32 {
		t.Errorf("KLOG_SECRET decodes to %d bytes, %v", len(key), err)
	}
	if env["KLOG_LISTEN"] != "127.0.0.1:0" {
		t.Errorf("KLOG_LISTEN = %q", env["KLOG_LISTEN"])
	}
}

// A phase outside the plan would skip the test on Go for good.
func TestGoFrom_RefusesPhasesOutsideThePlan(t *testing.T) {
	for _, phase := range []int{1, 11, 44} {
		rec := &fakeTB{TB: t}
		rec.capture(func() { GoFrom(rec, phase) })
		if !strings.Contains(rec.fatal, "parity phases are 2 to 10") {
			t.Errorf("GoFrom(%d): %q", phase, rec.fatal)
		}
	}
}

// Both apps run at the fixtures' bcrypt cost, and that cost is one the Go
// configuration accepts.
func TestBcryptCost_SameOnBothTargets(t *testing.T) {
	php := phpEnv(phpEnvSpec{root: "/r", shared: "/s", mailPort: 1})
	goE := goEnv(goEnvSpec{dataDir: "/x", mailPort: 1})
	want := fmt.Sprint(BcryptCost)
	if php["BCRYPT_ROUNDS"] != want || goE["KLOG_BCRYPT_COST"] != want {
		t.Errorf("BCRYPT_ROUNDS %q, KLOG_BCRYPT_COST %q, fixtures %d", php["BCRYPT_ROUNDS"], goE["KLOG_BCRYPT_COST"], BcryptCost)
	}
	if BcryptCost < 10 || BcryptCost > 15 {
		t.Errorf("BcryptCost %d is outside KLOG_BCRYPT_COST's 10 to 15", BcryptCost)
	}
}

// Shutdown must not wait for killGroup's deadline: on Linux a killed reaper
// stays in its group as a zombie until it is reaped.
func TestTemplate_RemoveIsPrompt(t *testing.T) {
	tp := &template{dir: t.TempDir()}
	if err := tp.startReaper(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	tp.remove()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("remove took %s", d)
	}
	if _, err := os.Stat(tp.dir); !os.IsNotExist(err) {
		t.Errorf("template folder still there: %v", err)
	}
	if !groupGone(tp.reaper.Process.Pid, time.Second) {
		t.Error("the reaper's group survived")
	}
}

func TestGoAppLog_KeepsEverythingButReadinessAndRequests(t *testing.T) {
	log := `{"time":"x","level":"WARN","msg":"Media conversion","report":"image engine: none"}` + "\n" +
		`{"time":"x","level":"INFO","msg":"Media conversion","report":"image engine: libheif"}` + "\n" +
		`{"time":"x","level":"ERROR","msg":"Media conversion"}` + "\n" +
		"listening on http://127.0.0.1:5000\n" +
		`{"time":"x","level":"INFO","msg":"request","status":200}` + "\n" +
		`{"time":"x","level":"INFO","msg":"settings saved"}` + "\n" +
		`{"time":"x","level":"ERROR","msg":"request","err":"boom"}` + "\n" +
		"http: panic serving 127.0.0.1:1234: oops\n\n"
	want := `{"time":"x","level":"ERROR","msg":"Media conversion"}` + "\n" +
		`{"time":"x","level":"INFO","msg":"settings saved"}` + "\n" +
		`{"time":"x","level":"ERROR","msg":"request","err":"boom"}` + "\n" +
		"http: panic serving 127.0.0.1:1234: oops\n"
	if got := goAppLog(log); got != want {
		t.Errorf("goAppLog =\n%s\nwant\n%s", got, want)
	}
	if got := goAppLog("listening on http://127.0.0.1:5000\n"); got != "" {
		t.Errorf("readiness alone gave %q", got)
	}
	if GoMediaReportMsg != app.MediaReportMsg {
		t.Errorf("GoMediaReportMsg %q, the app logs %q", GoMediaReportMsg, app.MediaReportMsg)
	}
	if GoDemoResetMsg != app.DemoResetMsg {
		t.Errorf("GoDemoResetMsg %q, the app logs %q", GoDemoResetMsg, app.DemoResetMsg)
	}
	if got := goAppLog(`{"level":"INFO","msg":"Demo reset complete"}` + "\n"); got != "" {
		t.Errorf("a finished reset gave %q", got)
	}
}

// A ~/.sqliterc must not reach the fixture writer. macOS's sqlite3 ignores
// HOME, so this test can only fail on Linux (CI) without the -init override.
func TestPHPWriter_IgnoresSqliterc(t *testing.T) {
	bin, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Skip("no sqlite3")
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".sqliterc"), []byte(".mode json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	w := &phpWriter{dbPath: filepath.Join(t.TempDir(), "x.sqlite"), sqlite3: bin}
	out, err := w.run("SELECT 1 AS a;")
	if err != nil || out != "1" {
		t.Errorf("run = %q, %v; want \"1\"", out, err)
	}
}

func TestGoBuildArgs_FollowRaceMode(t *testing.T) {
	got := strings.Join(goBuildArgs("bin"), " ")
	want := "build -tags klogparity -o bin ./cmd/klog"
	if raceEnabled {
		want = "build -tags klogparity -race -o bin ./cmd/klog"
	}
	if got != want {
		t.Errorf("goBuildArgs = %q, want %q", got, want)
	}
}

// php -S sees the process environment only through $_ENV, so the harness's
// settings must fill it even where php.ini says GPCS, as in CI.
func TestPHPArgs_FillEnvUnderGPCS(t *testing.T) {
	args := append([]string{"-d", "variables_order=GPCS"}, phpArgs()...)
	cmd := exec.Command(PHPBin(), append(args, "-r", `echo isset($_ENV["KLOG_HARNESS_PROBE"]) ? "yes" : "no";`)...)
	cmd.Env = append(os.Environ(), "KLOG_HARNESS_PROBE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if string(out) != "yes" {
		t.Fatalf("$_ENV under the harness's settings: %s, want it filled", out)
	}
}

// TestGoWriter_WritesMedia: the Go app reads a media fixture as its own
// row, an original filename with NUL and control bytes included, and a
// trashed row is not served.
func TestGoWriter_WritesMedia(t *testing.T) {
	w, db, _ := goTestWriter(t)
	ctx := context.Background()
	uid, err := w.CreateUser(User{Email: "ana@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	mid, err := w.CreateMemory(Memory{UserID: uid})
	if err != nil {
		t.Fatal(err)
	}
	const original = "a\r\n\x00'b\".jpg"
	id, err := w.CreateMedia(Media{MemoryID: mid, Filename: "f1", OriginalFilename: original, MimeType: "image/heic",
		Type: "image", Path: "uploads/2026/01/f1.heic", Size: 7, Status: "pending", Order: 2, Metadata: `{"width":1}`})
	if err != nil {
		t.Fatal(err)
	}
	m, ok, err := store.MediaByFilename(ctx, db.Read(), "f1")
	if err != nil || !ok {
		t.Fatalf("media f1: %v %v", ok, err)
	}
	want := store.Media{ID: id, MediableType: store.MediableMemory, MediableID: mid, Filename: "f1", OriginalFilename: original,
		MimeType: "image/heic", Size: 7, Path: "uploads/2026/01/f1.heic", Type: store.MediaImage, Metadata: store.NewText(`{"width":1}`),
		Order: 2, ProcessingStatus: store.ProcessingPending}
	m.CreatedAt, m.UpdatedAt = store.Text{}, store.Text{}
	if m != want {
		t.Errorf("media %+v\nwant  %+v", m, want)
	}
	if _, err := w.CreateMedia(Media{MemoryID: mid, Filename: "f2", MimeType: "image/jpeg", Type: "image", Path: "p", Trashed: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.MediaByFilename(ctx, db.Read(), "f2"); ok || err != nil {
		t.Errorf("a trashed fixture is served: %v %v", ok, err)
	}
	if _, err := w.CreateMedia(Media{Filename: "f3"}); err == nil {
		t.Error("a media fixture without its required fields was written")
	}
	shot := Media{ClippingID: 7, Filename: "f4", MimeType: "image/png", Type: "image", Path: "p4"}
	if _, err := w.CreateMedia(shot); err != nil {
		t.Fatal(err)
	}
	if m, ok, err := store.MediaByFilename(ctx, db.Read(), "f4"); err != nil || !ok ||
		m.MediableType != store.MediableWebClipping || m.MediableID != 7 {
		t.Errorf("a screenshot fixture: %+v, %v %v", m, ok, err)
	}
	shot.MemoryID, shot.Filename = mid, "f5"
	if _, err := w.CreateMedia(shot); err == nil {
		t.Error("a media fixture on both a memory and a clipping was written")
	}
}
