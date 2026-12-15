package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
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

func TestServe_ReportsBoundPortAndAnswers404(t *testing.T) {
	env, dir := testEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	var errOut bytes.Buffer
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
	for _, path := range []string{"/", "/login", "/robots.txt"} {
		resp, err := http.Get(m[1] + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || len(body) != 0 {
			t.Errorf("GET %s: %d with %d bytes, want 404 with an empty body", path, resp.StatusCode, len(body))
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
	if errOut.Len() != 0 {
		t.Errorf("serve logged at start or stop: %q", errOut.String())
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
