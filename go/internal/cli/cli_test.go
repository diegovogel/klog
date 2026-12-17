package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/jobs"
	"github.com/diegovogel/klog/internal/proc"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

var listeningRE = regexp.MustCompile(`^listening on (http://127\.0\.0\.1:[1-9][0-9]*)$`)

var testSecret = base64.StdEncoding.EncodeToString([]byte("cli-test-secret-of-32-bytes-long"))

// testEnv is a valid configuration with a fresh data folder.
func testEnv(t *testing.T, extra ...string) ([]string, string) {
	t.Helper()
	dir := t.TempDir()
	return append([]string{
		"PATH=/usr/bin",
		"KLOG_URL=http://127.0.0.1",
		"KLOG_DATA_DIR=" + dir,
		"KLOG_SECRET=" + testSecret,
		"KLOG_MAIL_TRANSPORT=log",
		"KLOG_LISTEN=127.0.0.1:0",
	}, extra...), dir
}

func run(t *testing.T, env []string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Main(context.Background(), args, IO{In: strings.NewReader(""), Out: &out, Err: &errOut, Env: env})
	return code, out.String(), errOut.String()
}

func TestMain_UsageOnUnknownOrMissingCommand(t *testing.T) {
	env, _ := testEnv(t)
	for _, args := range [][]string{nil, {"migrate"}, {"--bogus", "version"}, {"config"}, {"config", "show"},
		{"backup"}, {"backup", "a", "b"}, {"import-laravel", "--from=x"}, {"serve", "extra"}} {
		code, _, errOut := run(t, env, args...)
		if code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}

func TestVersion(t *testing.T) {
	code, out, errOut := run(t, nil, "version")
	if code != 0 || !strings.HasPrefix(out, "klog dev\ngo go") || !strings.Contains(out, "schema supported 1\n") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if !strings.Contains(out, "schema of the database: unknown") {
		t.Errorf("without configuration: %q", out)
	}

	env, dir := testEnv(t)
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	_, out, _ = run(t, env, "version")
	if !strings.Contains(out, "schema of the database 1\n") {
		t.Errorf("with a database: %q", out)
	}
}

func TestConfigCheck(t *testing.T) {
	env, _ := testEnv(t, "KLOG_SMTP_PASSWORD=smtp-pass-123", "KLOG_MAX_REQUEST_SIZE=2097152",
		"KLOG_UPLOAD_PART_MAX_SIZE=2097152", "KLOG_LISTEN=0.0.0.0:9000")
	code, out, errOut := run(t, env, "config", "check")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"KLOG_SECRET=[redacted]\n", "KLOG_SMTP_PASSWORD=[redacted]\n", "KLOG_APP_NAME=Klog\n",
		"nginx client_max_body_size 3145728;\n", "warning: KLOG_LISTEN 0.0.0.0:9000"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, testSecret) || strings.Contains(out, "smtp-pass-123") {
		t.Fatal("config check printed a secret")
	}

	code, _, errOut = run(t, []string{"KLOG_BCRYPT_COST=99"}, "config", "check")
	if code != 1 || !strings.Contains(errOut, "KLOG_BCRYPT_COST") || !strings.Contains(errOut, "KLOG_URL: required") {
		t.Fatalf("invalid config: exit %d, %q", code, errOut)
	}
}

func TestConfigCheck_EnvFile(t *testing.T) {
	env, _ := testEnv(t)
	file := filepath.Join(t.TempDir(), "klog.env")
	if err := os.WriteFile(file, []byte("KLOG_APP_NAME=\"From File\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := run(t, env, "--env-file="+file, "config", "check")
	if code != 0 || !strings.Contains(out, "KLOG_APP_NAME=From File\n") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
}

// TestConfigCheck_PrintsTheUploadCapAppUses: an unset
// KLOG_UPLOAD_MAX_FILE_SIZE prints the value app resolves it to (500 MB, or
// 25 MB in demo mode), a set one prints as set.
func TestConfigCheck_PrintsTheUploadCapAppUses(t *testing.T) {
	for extra, want := range map[string]string{
		"KLOG_DEMO=false":                   "524288000",
		"KLOG_DEMO=true":                    "26214400",
		"KLOG_UPLOAD_MAX_FILE_SIZE=2097152": "2097152",
	} {
		env, _ := testEnv(t, extra)
		code, out, errOut := run(t, env, "config", "check")
		if code != 0 || !strings.Contains(out, "\nKLOG_UPLOAD_MAX_FILE_SIZE="+want+"\n") {
			t.Errorf("%s: exit %d, stderr %q, out:\n%s", extra, code, errOut, out)
		}
	}
}

func TestBackup(t *testing.T) {
	env, dir := testEnv(t)
	dest := filepath.Join(t.TempDir(), "backup.sqlite")
	if code, _, errOut := run(t, env, "backup", dest); code != 1 || !strings.Contains(errOut, "klog backup:") {
		t.Fatalf("backup without a database: exit %d, %q", code, errOut)
	}
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	if code, out, errOut := run(t, env, "backup", dest); code != 0 || !strings.Contains(out, "Backed up") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if v, err := store.SchemaVersion(context.Background(), dest, sqlite.Default); err != nil || v != 1 {
		t.Fatalf("backup schema %d, %v", v, err)
	}
	if code, _, errOut := run(t, env, "backup", dest); code != 1 || !strings.Contains(errOut, "already exists") {
		t.Fatalf("second backup to the same file: exit %d, %q", code, errOut)
	}
}

// Codex review: an empty klog.sqlite (a touch, or a first start that stopped
// before migrating) gave a "successful" backup holding nothing.
func TestBackup_RefusesAnEmptyDatabase(t *testing.T) {
	env, dir := testEnv(t)
	if err := os.WriteFile(filepath.Join(dir, "klog.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "backup.sqlite")
	code, out, errOut := run(t, env, "backup", dest)
	if code != 1 || strings.Contains(out, "Backed up") || !strings.Contains(errOut, "not a Klog database") {
		t.Fatalf("exit %d, out %q, err %q", code, out, errOut)
	}
	if _, err := os.Stat(dest); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a backup file was written: %v", err)
	}
}

func TestImportLaravel_RefusesAMissingSource(t *testing.T) {
	env, _ := testEnv(t)
	code, _, errOut := run(t, env, "import-laravel", "--from="+t.TempDir(), "--to="+filepath.Join(t.TempDir(), "d"))
	if code != 1 || !strings.Contains(errOut, ".env") {
		t.Fatalf("exit %d, %q", code, errOut)
	}
}

func TestServe_ReportsBoundPortAndServesTheApp(t *testing.T) {
	env, dir := testEnv(t)
	if err := os.MkdirAll(filepath.Join(dir, "tmp", "http", "left-by-a-crash"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A work folder a killed process left: its owner.lock is not held.
	orphan := filepath.Join(dir, "tmp", "999999")
	if err := os.MkdirAll(filepath.Join(orphan, "convert"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan, "owner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(dir, "tmp", strconv.Itoa(os.Getpid()))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	var errOut syncBuffer
	exit := make(chan int, 1)
	go func() {
		exit <- Main(ctx, []string{"serve"}, IO{Out: pw, Err: &errOut, Env: env})
		pw.Close()
	}()

	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("reading the listening line: %v (stderr %q)", err, errOut.String())
	}
	m := listeningRE.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
	if m == nil {
		t.Fatalf("first line %q is not the readiness line", line)
	}
	if _, err := os.Stat(filepath.Join(dir, "tmp", "http")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the spool a previous run left is still there: %v", err)
	}
	if _, err := os.Stat(orphan); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the work folder a killed process left is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(own, "owner.lock")); err != nil {
		t.Errorf("the server's own work folder: %v", err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]int{"/": http.StatusFound, "/login": http.StatusOK, "/robots.txt": http.StatusOK, "/nope": http.StatusNotFound} {
		resp, err := client.Get(m[1] + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s: %d, want %d", path, resp.StatusCode, want)
		}
	}

	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Errorf("serve exited %d after cancel: %s", code, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop after its context was cancelled")
	}
	if _, err := os.Stat(own); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("serve left its work folder: %v", err)
	}
	for _, rec := range strings.Split(strings.TrimSpace(errOut.String()), "\n") {
		if !strings.Contains(rec, `"msg":"request"`) && !strings.Contains(rec, `"msg":"`+app.MediaReportMsg+`"`) {
			t.Errorf("serve logged something other than a request record or the media report: %q", rec)
		}
	}
	if !strings.Contains(errOut.String(), `"msg":"`+app.MediaReportMsg+`"`) {
		t.Error("serve did not log the media conversion report")
	}
	if v, err := store.SchemaVersion(context.Background(), filepath.Join(dir, "klog.sqlite"), sqlite.Default); err != nil || v != 1 {
		t.Errorf("serve did not migrate: %d, %v", v, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "klog.sqlite-wal")); err == nil {
		if st, _ := os.Stat(filepath.Join(dir, "klog.sqlite-wal")); st.Size() != 0 {
			t.Error("the WAL was not checkpointed at shutdown")
		}
	}
}

// TestServe_ShutdownWithLongRequest is 8.3's shutdown test: a request
// whose body stalls keeps the server up for the grace period, is then cut,
// and the app still closes cleanly. A job blocked in a program run keeps
// running through the grace period (the worker stops after HTTP, step 3),
// is then killed and goes back to the queue with its attempt refunded.
// The media stream joins it with media serving.
func TestServe_ShutdownWithLongRequest(t *testing.T) {
	grace, cut := shutdownGrace, shutdownCut
	shutdownGrace, shutdownCut = 500*time.Millisecond, 500*time.Millisecond
	defer func() { shutdownGrace, shutdownCut = grace, cut }()

	started := make(chan struct{})
	runner := testkit.NewRunner(t, testkit.Step{Path: "/usr/bin/ffmpeg", Block: true, Started: started})
	var stoppedAt atomic.Pointer[time.Time]
	var jobID int64
	beforeServe = func(a *app.App) {
		a.JobHandlers["probe"] = jobs.Handler{
			Run: func(ctx context.Context, _ jobs.Job) error {
				_, err := runner.Run(ctx, proc.Cmd{Path: "/usr/bin/ffmpeg", Args: []string{"-i", "in.mov"}})
				now := time.Now()
				stoppedAt.Store(&now)
				return err
			},
			Timeout: time.Hour,
		}
		err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
			if err := store.EnqueueJob(context.Background(), tx, "probe", "{}", 2, a.Clock.Now()); err != nil {
				return err
			}
			return tx.QueryRowContext(context.Background(), `SELECT max(id) FROM jobs`).Scan(&jobID)
		})
		if err != nil {
			t.Error(err)
		}
	}
	defer func() { beforeServe = nil }()

	env, dir := testEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	var errOut syncBuffer
	exit := make(chan int, 1)
	go func() {
		exit <- Main(ctx, []string{"serve"}, IO{Out: pw, Err: &errOut, Env: env})
		pw.Close()
	}()
	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("reading the listening line: %v (stderr %q)", err, errOut.String())
	}
	m := listeningRE.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
	if m == nil {
		t.Fatalf("first line %q is not the readiness line", line)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not start")
	}

	conn, err := net.Dial("tcp", strings.TrimPrefix(m[1], "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "POST /login HTTP/1.1\r\nHost: localhost\r\n"+
		"Content-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\n\r\n_token="); err != nil {
		t.Fatal(err)
	}
	// Let the server start reading the body before the stop.
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Errorf("serve exited %d: %s", code, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop")
	}
	if took := time.Since(start); took < shutdownGrace {
		t.Errorf("serve stopped after %v, before the %v grace", took, shutdownGrace)
	}
	if at := stoppedAt.Load(); at == nil || at.Sub(start) < shutdownGrace {
		t.Errorf("the job was stopped at %v, before HTTP's %v grace ended", at, shutdownGrace)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadAll(conn); err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("the stalled request was not cut: %v", err)
	}
	if strings.Contains(errOut.String(), `"level":"ERROR"`) {
		t.Errorf("serve logged an error: %s", errOut.String())
	}
	if v, err := store.SchemaVersion(context.Background(), filepath.Join(dir, "klog.sqlite"), sqlite.Default); err != nil || v != 1 {
		t.Errorf("the database did not close cleanly: %d, %v", v, err)
	}
	db, err := store.Open(context.Background(), filepath.Join(dir, "klog.sqlite"), sqlite.Default, store.Options{Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	j, ok, err := store.JobByID(context.Background(), db.Read(), jobID)
	if err != nil || !ok || j.State != store.JobQueued || j.Attempts != 0 || j.LastError.Valid {
		t.Errorf("the stopped job: %+v, %v, %v", j, ok, err)
	}
	if calls := runner.Calls(); len(calls) != 1 {
		t.Errorf("program runs %v", calls)
	}
}

func TestMaintenance_OnAndOff(t *testing.T) {
	env, dir := testEnv(t)
	marker := filepath.Join(dir, "maintenance")
	for _, step := range []struct{ arg, out string }{
		{"off", "Application is already up.\n"},
		{"on", "Application is now in maintenance mode.\n"},
		{"on", "Maintenance mode options updated.\n"},
		{"off", "Application is now live.\n"},
	} {
		code, out, errOut := run(t, env, "maintenance", step.arg)
		if code != 0 || out != step.out || errOut != "" {
			t.Errorf("maintenance %s: exit %d, out %q, err %q; want %q", step.arg, code, out, errOut, step.out)
		}
		_, err := os.Stat(marker)
		if on := err == nil; on != (step.arg == "on") {
			t.Errorf("maintenance %s: marker present = %v", step.arg, on)
		}
	}
}

func TestMaintenance_Usage(t *testing.T) {
	env, _ := testEnv(t)
	for _, args := range [][]string{{"maintenance"}, {"maintenance", "down"}, {"maintenance", "on", "off"}} {
		if code, _, errOut := run(t, env, args...); code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}

// syncBuffer is a bytes.Buffer safe for the server's goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestServe_BindFailureIsAnError(t *testing.T) {
	env, _ := testEnv(t, "KLOG_LISTEN=127.0.0.1:not-a-port")
	code, _, errOut := run(t, env, "serve")
	if code != 1 || !strings.Contains(errOut, "klog serve:") {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}

	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	env, _ = testEnv(t, "KLOG_LISTEN="+ln.Addr().String())
	code, _, errOut = run(t, env, "serve")
	if code != 1 || !strings.Contains(errOut, "address already in use") {
		t.Errorf("port taken: exit %d, stderr %q", code, errOut)
	}
}

// migrate creates a migrated database at path and closes it.
func migrate(t *testing.T, path string) {
	t.Helper()
	db, err := store.Open(context.Background(), path, sqlite.Default, store.Options{Migrate: true, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// startServe runs serve with env until the returned stop is called, and
// returns the address it listens on. stop cancels it and returns its exit
// code and stderr.
func startServe(t *testing.T, env []string) (string, func() (int, string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	errOut := &syncBuffer{}
	exit := make(chan int, 1)
	go func() {
		exit <- Main(ctx, []string{"serve"}, IO{Out: pw, Err: errOut, Env: env})
		pw.Close()
	}()
	stop := func() (int, string) {
		cancel()
		select {
		case code := <-exit:
			return code, errOut.String()
		case <-time.After(10 * time.Second):
			t.Fatal("serve did not stop after its context was cancelled")
			return 0, ""
		}
	}
	line, err := bufio.NewReader(pr).ReadString('\n')
	m := listeningRE.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
	if err != nil || m == nil {
		code, stderr := stop()
		t.Fatalf("serve did not start: line %q, %v, exit %d, stderr %q", line, err, code, stderr)
	}
	go func() { _, _ = io.Copy(io.Discard, pr) }()
	return strings.TrimPrefix(m[1], "http://"), stop
}

// fileSum is a file's SHA-256, or "missing".
func fileSum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "missing"
	}
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// TestServe_SecondServeOnTheSameDataFolderIsRefused is an overlapping
// restart: a second serve on the running server's data folder and address
// must refuse on data/klog.lock before it sweeps the running server's
// request spool (in its own tmp/<pid>/; the test runs both in one process)
// or touches the database (architecture 8.1).
func TestServe_SecondServeOnTheSameDataFolderIsRefused(t *testing.T) {
	env, dir := testEnv(t)
	addr, stop := startServe(t, env)
	part := filepath.Join(dir, "tmp", strconv.Itoa(os.Getpid()), "http", "in-flight", "part-1")
	if err := os.MkdirAll(filepath.Dir(part), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part, []byte("an upload in progress"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbFiles := []string{"klog.sqlite", "klog.sqlite-wal"}
	before := map[string]string{}
	for _, name := range dbFiles {
		before[name] = fileSum(t, filepath.Join(dir, name))
	}

	second := append([]string{}, env...)
	for i, kv := range second {
		if strings.HasPrefix(kv, "KLOG_LISTEN=") {
			second[i] = "KLOG_LISTEN=" + addr
		}
	}
	code, _, errOut := run(t, second, "serve")
	if code != 1 || !strings.Contains(errOut, "another klog process") || !strings.Contains(errOut, "klog.lock") {
		t.Errorf("second serve: exit %d, stderr %q", code, errOut)
	}
	if b, err := os.ReadFile(part); err != nil || string(b) != "an upload in progress" {
		t.Errorf("the running server's spool file: %q, %v", b, err)
	}
	for _, name := range dbFiles {
		if got := fileSum(t, filepath.Join(dir, name)); got != before[name] {
			t.Errorf("%s changed", name)
		}
	}

	resp, err := (&http.Client{}).Get("http://" + addr + "/login")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the first server after the refusal: GET /login %d", resp.StatusCode)
	}
	if code, stderr := stop(); code != 0 {
		t.Errorf("first serve exited %d: %s", code, stderr)
	}
}

// TestServe_ReleasesTheLockAtShutdown: after a clean stop the next serve
// on the same data folder starts (architecture 8.3 step 6).
func TestServe_ReleasesTheLockAtShutdown(t *testing.T) {
	env, _ := testEnv(t)
	_, stop := startServe(t, env)
	if code, stderr := stop(); code != 0 {
		t.Fatalf("first serve exited %d: %s", code, stderr)
	}
	_, stop = startServe(t, env)
	if code, stderr := stop(); code != 0 {
		t.Errorf("second serve exited %d: %s", code, stderr)
	}
}

// TestServe_FindsTheProgramsOnItsPATH: serve looks the conversion programs
// up on the process's PATH (the last PATH entry wins, as the environment
// does), so the report does not call ffmpeg missing when it is there.
func TestServe_FindsTheProgramsOnItsPATH(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env, _ := testEnv(t, "PATH="+bin)
	_, stop := startServe(t, env)
	code, stderr := stop()
	if code != 0 {
		t.Fatalf("serve exited %d: %s", code, stderr)
	}
	var report string
	for _, rec := range strings.Split(strings.TrimSpace(stderr), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(rec), &r) == nil && r["msg"] == app.MediaReportMsg {
			report, _ = r["report"].(string)
		}
	}
	_, missing, _ := strings.Cut(report, "missing: ")
	missing, _, _ = strings.Cut(missing, ";")
	if report == "" || !strings.Contains(missing, "heif-dec") || strings.Contains(missing, "ffmpeg") || strings.Contains(missing, "ffprobe") {
		t.Errorf("report %q", report)
	}
}
