package cli

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/config"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// openData opens the database a command left in the data folder.
func openData(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(dir, "klog.sqlite"), sqlite.Default, store.Options{Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// column is every row of a one-column query.
func column(t *testing.T, db *store.DB, query string) (out []string) {
	t.Helper()
	rows, err := db.Read().QueryContext(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func runSQL(t *testing.T, db *store.DB, query string) {
	t.Helper()
	if err := db.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(), query)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

const emailsSQL = `SELECT email FROM users ORDER BY id`

func TestDemoMode_DemoResetSafetyGuard_RefusesToRunOutsideDemoMode(t *testing.T) {
	env, dir := testEnv(t)
	code, out, errOut := run(t, env, "demo", "reset")
	if code != 1 || !strings.Contains(out, "only available when KLOG_DEMO=true") || errOut != "" {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
	// Nothing is opened, so nothing can be deleted.
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the data folder holds %v, %v", entries, err)
	}
}

func TestDemoMode_DemoResetSafetyGuard_SkipsWhenAnotherResetAlreadyHoldsTheLock(t *testing.T) {
	env, dir := testEnv(t, "KLOG_DEMO=true")
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	db := openData(t, dir)
	// Not the demo's, so a typed reset asks first.
	runSQL(t, db, `INSERT INTO users (name, email, password) VALUES ('visitor', 'visitor@example.test', 'p')`)

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	release, ok, err := config.TryFlock(root, config.LockName, false)
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	code, out, errOut := run(t, env, "demo", "reset")
	if code != 0 || !strings.Contains(out, "skipping") || errOut != "" {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
	if got := column(t, db, emailsSQL); !slices.Equal(got, []string{"visitor@example.test"}) {
		t.Errorf("accounts %q", got)
	}
	if _, err := root.Stat("maintenance"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("maintenance: %v", err)
	}
	release()

	code, out, errOut = runWith(t, env, "yes\n", "demo", "reset")
	if code != 0 || !strings.Contains(out, "This may not be the demo's data: the database has an account the demo did not make") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	want := "Application is now in maintenance mode.\nClearing demo media…\nRebuilding database…\n" +
		"Evicting stale sessions…\nSeeding demo content…\nRebuilding search index…\nApplication is now live.\n" +
		"Demo reset complete.\n"
	if !strings.HasSuffix(out, want) {
		t.Errorf("out %q", out)
	}
	if got := column(t, db, emailsSQL); !slices.Equal(got, []string{"demo@example.com", "alex@example.com"}) {
		t.Errorf("accounts %q", got)
	}
	// The demo's own data goes without a question.
	if code, out, errOut = run(t, env, "demo", "reset"); code != 0 || out != want {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
}

// A family's folder with KLOG_DEMO=true set by mistake (D138).
func TestDemoReset_AsksBeforeWipingWhatTheDemoDidNotMake(t *testing.T) {
	env, dir := testEnv(t, "KLOG_DEMO=true")
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	db := openData(t, dir)
	runSQL(t, db, `INSERT INTO users (name, email, password) VALUES ('family', 'family@example.test', 'p')`)
	photo := filepath.Join(dir, "media", "kept.jpg")
	if err := os.MkdirAll(filepath.Dir(photo), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(photo, []byte("photo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, stdin := range []string{"", "\n", "no\n"} {
		code, out, _ := runWith(t, env, stdin, "demo", "reset")
		if code != 1 || !strings.Contains(out, "A reset deletes every memory, account and file in "+dir) || !strings.Contains(out, "Command cancelled.") {
			t.Errorf("answer %q: exit %d, out %q", stdin, code, out)
		}
		_, err := os.Stat(photo)
		if got := column(t, db, emailsSQL); !slices.Equal(got, []string{"family@example.test"}) || err != nil {
			t.Fatalf("answer %q: accounts %q, file %v", stdin, got, err)
		}
	}
	if code, out, errOut := runWith(t, env, "", "demo", "reset", "--force"); code != 0 || strings.Contains(out, "Are you sure") {
		t.Errorf("--force: exit %d, out %q, err %q", code, out, errOut)
	}
	if got := column(t, db, emailsSQL); !slices.Equal(got, []string{"demo@example.com", "alex@example.com"}) {
		t.Errorf("--force: accounts %q", got)
	}
}

// A failed reset is mailed once, as the exception PHP's seeder throws is. A
// refusal and a skip are not.
func TestDemoReset_FailureIsMailedOnceAndRefusalsAreNot(t *testing.T) {
	sink := startSlowSink(t)
	refused := mailingEnv(t, sink)
	if code, out, errOut := runWith(t, refused, "", "demo", "reset"); code != 1 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}

	env := mailingEnv(t, sink, "KLOG_DEMO=true")
	dir := envValue(env, "KLOG_DATA_DIR")
	db := openData(t, dir)
	runSQL(t, db, `CREATE TRIGGER no_children BEFORE INSERT ON children BEGIN SELECT RAISE(ABORT, 'seed boom'); END`)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	release, ok, err := config.TryFlock(root, config.LockName, false)
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	if code, out, errOut := runWith(t, env, "", "demo", "reset"); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	if mails := sink.got(); len(mails) != 0 {
		t.Fatalf("a refusal or a skip was mailed: %q", mails)
	}
	release()

	code, out, errOut := runWith(t, env, "", "demo", "reset")
	if code != 1 || !strings.Contains(out, "demo reset aborted at: ") || !strings.Contains(out, "Leaving the app in maintenance mode.") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
	if _, err := root.Stat("maintenance"); err != nil {
		t.Errorf("maintenance: %v", err)
	}
	if mails := sink.got(); len(mails) != 1 || !strings.Contains(mails[0], "seed boom") {
		t.Errorf("mails %q", mails)
	}
}

// serve gives the web server the gate a reset closes: a write it overtook is
// answered as the maintenance page.
func TestDemoMode_ServeRefusesAWriteAResetOvertook(t *testing.T) {
	var served *app.App
	beforeServe = func(a *app.App) { served = a }
	defer func() { beforeServe = nil }()
	env, _ := testEnv(t, "KLOG_DEMO=true")
	addr, stop := startServe(t, env)

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	page, err := client.Get("http://" + addr + "/login")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(page.Body)
	page.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	token := regexp.MustCompile(`name="_token" value="([^"]+)"`).FindSubmatch(body)
	if token == nil {
		t.Fatalf("no token on the login page: %s", body)
	}

	if err := served.Gate.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp, err := client.PostForm("http://"+addr+"/demo/login", url.Values{"_token": {string(token[1])}})
	served.Gate.Open()
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" {
		t.Errorf("status %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
	if code, stderr := stop(); code != 0 {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

// A server waits less for its error mail than a command: the supervisor
// kills it at stopwaitsecs=60 (go/deploy/README.md).
func TestServe_WaitsAShorterTimeForErrorMail(t *testing.T) {
	got := serveAppOptions(&environment{}).MailDrain
	stop := app.DefaultGrace + app.DefaultCut + app.DefaultWorkerStop + app.DefaultRemovalsDrain + got
	if got != app.ServeMailDrain || stop >= time.Minute {
		t.Errorf("serve waits %v for mail, %v in all", got, stop)
	}
}

// A reset waits for `klog backup --media` to finish, and says so.
func TestDemoReset_SaysItWaitsForAMediaBackup(t *testing.T) {
	env, dir := testEnv(t, "KLOG_DEMO=true")
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("locks", 0o700); err != nil {
		t.Fatal(err)
	}
	release, ok, err := config.TryFlock(root, config.FileRemovalsLock, false)
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	release = sync.OnceFunc(release)
	defer release()

	var out syncBuffer
	exit := make(chan int, 1)
	go func() {
		exit <- Main(context.Background(), []string{"demo", "reset"},
			IO{In: strings.NewReader(""), Out: &out, Err: io.Discard, Env: env})
	}()
	const line = "Waiting for a media backup to finish…\n"
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(out.String(), line); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not said: %q", out.String())
		}
	}
	select {
	case code := <-exit:
		t.Fatalf("did not wait: exit %d\n%s", code, out.String())
	default:
	}
	release()
	if code := <-exit; code != 0 || strings.Count(out.String(), line) != 1 {
		t.Errorf("exit %d\n%s", code, out.String())
	}
}
