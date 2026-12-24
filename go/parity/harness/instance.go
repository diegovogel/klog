package harness

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Options changes how an instance is started. There is deliberately no
// option for concurrent PHP workers: `php -S` with PHP_CLI_SERVER_WORKERS
// answers "database is locked" under parallel requests, so concurrency
// cases stay native tests (architecture 13.7). There is no Reset either: a
// test that needs a clean app starts another instance.
type Options struct {
	// Demo sets IS_DEMO=true (PHP) or KLOG_DEMO=true (Go), and the
	// instance starts holding the seeded demo: Go resets as it starts, so
	// PHP is given demo:reset before its server, as its deploy runs it.
	Demo bool

	// Env sets Laravel settings for this instance. Only the names in
	// overridable are accepted, and the interlock checks the result.
	Env map[string]string

	// ErrorsExpected skips the end-of-test check that the app logged
	// nothing and mailed no error to the maintainer.
	ErrorsExpected bool

	// Target, when set, starts that app whatever -target says: a case that
	// compares what the two apps store starts a PHP app beside the Go one.
	Target string

	// Prepare, when set, runs before a Go server starts, with its data folder
	// still empty: an import writes the folder the server then serves.
	Prepare func(*Instance)
}

// Instance is one running app with its own folder, database, mailbox and
// port.
type Instance struct {
	Target  string
	Root    string // instance folder
	BaseURL string // http://127.0.0.1:PORT
	Mail    *Sink

	// Fixtures writes rows into this instance's database in the schema of
	// its target. Use the CreateUser and CreateMemory helpers in tests.
	Fixtures Fixtures

	t        testing.TB
	tpl      *template
	opts     Options
	env      map[string]string
	proc     *process
	closed   bool
	exitSeen bool
}

// New starts a fresh instance and registers its cleanup with t. The test
// must have declared its phase with GoFrom.
func New(t testing.TB, opts Options) *Instance {
	t.Helper()
	if _, err := declaredPhase(t); err != nil {
		t.Fatal(err)
	}
	target, err := Target()
	if err != nil {
		t.Fatal(err)
	}
	if opts.Target != "" {
		target = opts.Target
	}
	if err := checkOverrides(opts.Env); err != nil {
		t.Fatal(err)
	}
	tpl, err := sharedTemplate(target)
	if err != nil {
		t.Fatalf("harness template: %v", err)
	}
	root, err := os.MkdirTemp(filepath.Join(tpl.dir, "instances"), "i-")
	if err != nil {
		t.Fatal(err)
	}
	i := &Instance{Target: target, Root: root, t: t, tpl: tpl, opts: opts}
	t.Cleanup(i.Close)

	if i.Mail, err = StartSink(); err != nil {
		t.Fatalf("smtp sink: %v", err)
	}
	if target == TargetGo {
		i.proc, err = i.startGo()
	} else {
		i.proc, err = i.startPHP()
	}
	if err != nil {
		t.Fatalf("start %s app: %v\nserver output:\n%s", target, err, tail(i.ServerLog(), 30))
	}
	i.BaseURL = "http://127.0.0.1:" + strconv.Itoa(i.proc.port)
	return i
}

func (i *Instance) startPHP() (*process, error) {
	if err := MakeStorageDirs(i.Root); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(i.Root, "klog.sqlite")
	if err := copyFile(i.tpl.dbPath, dbPath); err != nil {
		return nil, err
	}
	i.env = phpEnv(phpEnvSpec{root: i.Root, shared: i.tpl.dir, appKey: i.tpl.appKey, mailPort: i.Mail.Port,
		demo: i.opts.Demo, override: i.opts.Env})
	// The interlock runs on every instance's own environment, not only the
	// template's, so an option can never open a way around it.
	if err := checkPHPEnv(i.tpl.scan, i.env, i.Root, i.tpl.dir); err != nil {
		return nil, err
	}
	w, err := newPHPWriter(dbPath, i.tpl.appKey, i.tpl.repo)
	if err != nil {
		return nil, err
	}
	i.Fixtures = w
	if i.opts.Demo {
		// Not through Command: demo:reset drops every table, so it is not
		// on the allowlist of what a test may run.
		if out, err := i.tpl.artisan(i.env, "demo:reset"); err != nil {
			return nil, fmt.Errorf("artisan demo:reset: %v\n%s", err, out)
		}
	}

	router := filepath.Join(i.tpl.repo, "vendor", "laravel", "framework", "src", "Illuminate", "Foundation", "resources", "server.php")
	argv := []string{PHPBin()}
	argv = append(argv, phpArgs()...)
	// Every server is a new process with an empty opcache, so its first
	// request would compile the whole framework. The file cache lets the
	// servers of one run share compiled scripts from the template folder.
	argv = append(argv, "-d", "opcache.file_cache="+i.tpl.opcacheDir)
	// Port 0: PHP binds a free port and prints it, so there is no window in
	// which another process can take the port between choosing and binding.
	argv = append(argv, "-S", "127.0.0.1:0", router)
	return startProcess(processSpec{
		argv: argv,
		// server.php serves static files from the working directory. The
		// router only reads there; every write goes to the instance folder.
		dir:     filepath.Join(i.tpl.repo, "public"),
		env:     EnvList(i.env),
		logPath: i.serverLogPath(),
		readyRE: phpReadyRE,
	})
}

func (i *Instance) startGo() (*process, error) {
	dataDir := filepath.Join(i.Root, "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	i.env = goEnv(goEnvSpec{dataDir: dataDir, mailPort: i.Mail.Port, demo: i.opts.Demo})
	maps.Copy(i.env, goOverrides(i.opts.Env))
	// The app creates the database as it starts; the writer is used after.
	w, err := newGoWriter(filepath.Join(dataDir, "klog.sqlite"), i.env["KLOG_SECRET"], i.tpl.repo)
	if err != nil {
		return nil, err
	}
	i.Fixtures = w
	if i.opts.Prepare != nil {
		i.opts.Prepare(i)
	}
	return startProcess(processSpec{
		argv:    []string{i.tpl.binary, "serve"},
		dir:     i.Root,
		env:     EnvList(i.env),
		logPath: i.serverLogPath(),
		readyRE: goReadyRE,
	})
}

type goEnvSpec struct {
	dataDir  string
	mailPort int
	demo     bool
}

// goEnv is the Go app's whole environment, built from scratch (architecture
// section 7). The secret is fixed: the Go-schema fixture writer (goWriter)
// seals 2FA columns with it.
func goEnv(s goEnvSpec) map[string]string {
	return map[string]string{
		"PATH":                  os.Getenv("PATH"),
		"KLOG_LISTEN":           "127.0.0.1:0",
		"KLOG_URL":              appURL,
		"KLOG_DATA_DIR":         s.dataDir,
		"KLOG_SECRET":           base64.StdEncoding.EncodeToString([]byte("parity-harness-secret-32-bytes!!")),
		"KLOG_LOG_LEVEL":        "debug",
		"KLOG_MAIL_TRANSPORT":   "smtp",
		"KLOG_SMTP_HOST":        "127.0.0.1",
		"KLOG_SMTP_PORT":        strconv.Itoa(s.mailPort),
		"KLOG_SMTP_TLS":         "none",
		"KLOG_MAIL_FROM":        "klog@example.test",
		"KLOG_MAIL_FROM_NAME":   "Klog",
		"KLOG_MAINTAINER_EMAIL": MaintainerEmail,
		"KLOG_DEMO":             strconv.FormatBool(s.demo),
		"KLOG_BCRYPT_COST":      strconv.Itoa(BcryptCost),
		// A browser that can take no screenshot, so no case can start the
		// machine's own.
		"KLOG_CHROMIUM_PATH": "/usr/bin/false",
	}
}

func (i *Instance) serverLogPath() string { return filepath.Join(i.Root, "server.log") }

// Close stops the server and the sink, checks that the test left the app
// quiet, and removes the folder. New registers it with t.Cleanup.
func (i *Instance) Close() {
	if i.closed {
		return
	}
	i.closed = true
	if i.proc != nil {
		// A server that died after the test's last response is still a
		// failure. hasExited alone races the goroutine that reaps the
		// watchdog, so the port is tried too, and after the stop, how the
		// watchdog ended.
		exited := i.proc.hasExited() || i.proc.refusing()
		// Stopping first drains the server's output into server.log, so a
		// record written at the end of the last request is seen.
		i.proc.stop()
		if !i.opts.ErrorsExpected && !i.t.Failed() && !i.t.Skipped() {
			i.requireQuiet()
		}
		if !i.exitSeen && (exited || i.proc.diedOnItsOwn()) {
			i.t.Errorf("the %s server exited during the test", i.Target)
		}
	}
	if i.Mail != nil {
		i.Mail.Close()
	}
	if i.t.Failed() {
		i.t.Logf("server log (tail):\n%s", tail(i.ServerLog(), 30))
		if i.Target == TargetPHP {
			i.t.Logf("laravel.log (tail):\n%s", tail(i.AppLog(), 30))
		}
	}
	os.RemoveAll(i.Root)
}

// requireQuiet fails a test whose requests made the app log anything, or
// mail an error to the maintainer. It turns any unexpected warning or
// exception into a failure.
func (i *Instance) requireQuiet() {
	if log := i.AppLog(); log != "" {
		i.t.Errorf("the %s app logged something:\n%.800s", i.Target, log)
	}
	if _, ok := i.Mail.WaitFor(MaintainerEmail, 0); ok {
		i.t.Error("an error mail was sent to the maintainer")
	}
}

// checkAlive is called after every request: a server that has exited fails
// the test even when the request itself got an answer.
func (i *Instance) checkAlive(t testing.TB) {
	t.Helper()
	if i.proc != nil && i.proc.hasExited() {
		i.exitSeen = true
		t.Fatalf("the %s server has exited\nserver output:\n%s", i.Target, tail(i.ServerLog(), 30))
	}
}

// ServerLog is the server's own output: php -S request lines and PHP
// warnings, or the Go binary's stdout and stderr.
func (i *Instance) ServerLog() string { return readFile(i.serverLogPath()) }

// AppLog is what the app logged besides normal traffic: Laravel's
// storage/logs/laravel.log on PHP, and on Go every line of its stderr except
// the readiness line, the media conversion report serve logs at start (info,
// or warning when a program is missing: PHP finds out per job), a demo
// reset's record and the one request record per request (architecture 10),
// so a JSON error record and a plain-text panic both count.
func (i *Instance) AppLog() string {
	if i.Target != TargetPHP {
		return goAppLog(i.ServerLog())
	}
	return readFile(filepath.Join(i.Root, "storage", "logs", "laravel.log"))
}

func goAppLog(serverLog string) string {
	var b strings.Builder
	for _, line := range strings.Split(serverLog, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" || goReadyRE.MatchString(line) {
			continue
		}
		var rec struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && (rec.Level == "INFO" && (rec.Msg == GoRequestLogMsg || rec.Msg == GoDemoResetMsg) ||
			(rec.Level == "INFO" || rec.Level == "WARN") && rec.Msg == GoMediaReportMsg) {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// GoRequestLogMsg is the message of the Go app's per-request info record.
// web/requestlog.go writes that record with this message.
const GoRequestLogMsg = "request"

// GoMediaReportMsg is the message of the media conversion report serve
// logs once at start (app.MediaReportMsg).
const GoMediaReportMsg = "Media conversion"

// GoDemoResetMsg is the message of a finished demo reset (app.DemoResetMsg),
// which a demo instance logs as it starts.
const GoDemoResetMsg = "Demo reset complete"

// CreateUser writes a user fixture and returns its id.
func (i *Instance) CreateUser(u User) int64 {
	i.t.Helper()
	id, err := i.Fixtures.CreateUser(u)
	if err != nil {
		i.t.Fatalf("CreateUser: %v", err)
	}
	return id
}

// CreateMemory writes a memory fixture and returns its id.
func (i *Instance) CreateMemory(m Memory) int64 {
	i.t.Helper()
	id, err := i.Fixtures.CreateMemory(m)
	if err != nil {
		i.t.Fatalf("CreateMemory: %v", err)
	}
	return id
}

// SQL runs a statement against the instance database and returns its
// output. The domain tables have the same shape on both targets (plan,
// ground rule 6).
func (i *Instance) SQL(query string) string {
	i.t.Helper()
	out, err := i.Fixtures.Exec(query)
	if err != nil {
		i.t.Fatalf("SQL: %v", err)
	}
	return out
}

// Rows runs a query and returns its rows as column maps.
func (i *Instance) Rows(query string) []map[string]any {
	i.t.Helper()
	rows, err := i.Fixtures.Rows(query)
	if err != nil {
		i.t.Fatalf("Rows: %v", err)
	}
	return rows
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func tail(s string, lines int) string {
	parts := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}

// WaitFor polls cond until it holds or the timeout passes. Effects of a Go
// background worker are not there when the response returns, as they are
// with PHP's sync queue.
func WaitFor(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// MediaDir is the folder the app keeps media files in: the local disk on
// PHP (storage/app/private), data/media on Go.
func (i *Instance) MediaDir() string {
	if i.Target == TargetPHP {
		return filepath.Join(i.Root, "storage", "app", "private")
	}
	return filepath.Join(i.Root, "data", "media")
}

// ChunksDir is the folder of upload chunk parts: the local disk's
// uploads/chunks on PHP (UploadSession::chunksDirectory), data/chunks on Go.
func (i *Instance) ChunksDir() string {
	if i.Target == TargetPHP {
		return filepath.Join(i.Root, "storage", "app", "private", "uploads", "chunks")
	}
	return filepath.Join(i.Root, "data", "chunks")
}

// CreateMedia writes a media fixture's row and, when it has one, its file
// (0600 in 0700 folders, as both apps write them), and returns the row id.
func (i *Instance) CreateMedia(m Media) int64 {
	i.t.Helper()
	id, err := i.Fixtures.CreateMedia(m)
	if err != nil {
		i.t.Fatalf("CreateMedia: %v", err)
	}
	if !m.HasFile {
		return id
	}
	p := filepath.Join(i.MediaDir(), filepath.FromSlash(m.Path))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		i.t.Fatal(err)
	}
	if err := os.WriteFile(p, m.File, 0o600); err != nil {
		i.t.Fatal(err)
	}
	if !m.ModTime.IsZero() {
		if err := os.Chtimes(p, m.ModTime, m.ModTime); err != nil {
			i.t.Fatal(err)
		}
	}
	return id
}

// WaitForMedia waits until no media row is pending or processing: at once
// on PHP, whose sync queue converts inside the request, and after the Go
// worker has run (it polls every second). It fails the test after timeout.
func (i *Instance) WaitForMedia(timeout time.Duration) {
	i.t.Helper()
	settled := WaitFor(timeout, func() bool {
		out, err := i.Fixtures.Exec("SELECT count(*) FROM media WHERE processing_status IN ('pending', 'processing');")
		return err == nil && out == "0"
	})
	if !settled {
		i.t.Fatalf("media still pending or processing after %v: %s", timeout,
			i.SQL("SELECT id, mime_type, processing_status FROM media"))
	}
}
