package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// A template is built once per test process and target. For PHP it holds a migrated,
// empty database plus the compiled views, package manifests and opcache
// files that every instance shares read-only. For Go it holds the binary.
// Instance folders live inside it, so one removal cleans everything.
type template struct {
	target string
	dir    string
	repo   string

	// PHP
	dbPath     string
	appKey     string
	opcacheDir string
	scan       *settingsScan

	// Go
	binary string

	reaper     *exec.Cmd      // removes dir when this process dies
	pipe       io.WriteCloser // closing it (or dying) releases the reaper
	reaperDone chan struct{}  // closed once the reaper is reaped
}

var (
	tplMu sync.Mutex
	// One per target: a Go run may also start a PHP app to compare with
	// (Options.Target).
	templates  = map[string]*template{}
	tplErrs    = map[string]error{}
	shutDown   bool
	mainCalled bool
)

// Main runs the tests and then removes the template folders. Every test
// package that uses the harness calls it from TestMain:
//
//	func TestMain(m *testing.M) { harness.Main(m) }
func Main(m *testing.M) {
	tplMu.Lock()
	mainCalled = true
	tplMu.Unlock()
	code := m.Run()
	Shutdown()
	os.Exit(code)
}

// Shutdown removes the template folders and stops their reapers. Main calls
// it.
func Shutdown() {
	tplMu.Lock()
	defer tplMu.Unlock()
	for target, tpl := range templates {
		tpl.remove()
		delete(templates, target)
		shutDown = true
	}
}

func (t *template) remove() {
	if t.reaper != nil {
		// The reaper is reaped concurrently, as process.stop does: on Linux
		// a killed but unreaped leader stays in its group as a zombie, and
		// killGroup would keep finding it until its deadline.
		killGroup(t.reaper.Process.Pid)
		t.pipe.Close()
		<-t.reaperDone
	}
	os.RemoveAll(t.dir)
}

func sharedTemplate(target string) (*template, error) {
	tplMu.Lock()
	defer tplMu.Unlock()
	if !mainCalled {
		return nil, errors.New("call harness.Main(m) from TestMain, so the template folder is removed when the tests end")
	}
	if shutDown {
		return nil, errors.New("harness: Shutdown has run")
	}
	if templates[target] == nil && tplErrs[target] == nil {
		if t, err := buildTemplate(target); err != nil {
			tplErrs[target] = err
		} else {
			templates[target] = t
		}
	}
	return templates[target], tplErrs[target]
}

// reaperScript waits until the test process closes its end of the pipe (or
// dies, which closes it too), then removes the template folder. The pause
// lets the instances' own watchdogs kill their servers first. Plain POSIX sh:
// CI's /bin/sh is dash.
const reaperScript = `cat >/dev/null; sleep 1; rm -rf -- "$1"; sleep 1; rm -rf -- "$1"`

func buildTemplate(target string) (t *template, err error) {
	repo, err := RepoDir()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "klog-parity-")
	if err == nil {
		// macOS temp folders sit behind a symlink; PHP reports real paths.
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return nil, err
	}
	t = &template{target: target, dir: dir, repo: repo}
	if err := t.startReaper(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	defer func() {
		if err != nil {
			t.remove()
		}
	}()
	if err := os.MkdirAll(filepath.Join(dir, "instances"), 0o755); err != nil {
		return nil, err
	}
	if target == TargetGo {
		return t, t.buildGo()
	}
	return t, t.buildPHP()
}

func (t *template) startReaper() error {
	cmd := exec.Command("/bin/sh", "-c", reaperScript, "sh", t.dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	t.reaper, t.pipe, t.reaperDone = cmd, pipe, make(chan struct{})
	go func() { cmd.Wait(); close(t.reaperDone) }()
	return nil
}

func (t *template) buildGo() error {
	mod, err := ModuleDir()
	if err != nil {
		return err
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go target builds cmd/klog: %w", err)
	}
	t.binary = filepath.Join(t.dir, "klog")
	cmd := exec.Command(goBin, goBuildArgs(t.binary)...)
	cmd.Dir = mod
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build ./cmd/klog: %v\n%s", err, out)
	}
	return nil
}

func (t *template) buildPHP() error {
	t.dbPath = filepath.Join(t.dir, "klog.sqlite")
	t.opcacheDir = filepath.Join(t.dir, "opcache")
	if err := MakeStorageDirs(t.dir); err != nil {
		return err
	}
	for _, d := range []string{"views", "bootstrap-cache", "opcache"} {
		if err := os.MkdirAll(filepath.Join(t.dir, d), 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(t.dbPath, nil, 0o644); err != nil {
		return err
	}
	key, err := newAppKey()
	if err != nil {
		return err
	}
	t.appKey = key
	if t.scan, err = scanSettings(t.repo); err != nil {
		return err
	}
	env := phpEnv(phpEnvSpec{root: t.dir, shared: t.dir, appKey: t.appKey, mailPort: 1})
	if err := checkPHPEnv(t.scan, env, t.dir, t.dir); err != nil {
		return fmt.Errorf("refusing to run PHP: %w", err)
	}
	// Nothing that writes runs until PHP itself reports that every path it
	// will touch is inside the template folder.
	if err := t.verifyIsolation(env); err != nil {
		return fmt.Errorf("refusing to migrate: %w", err)
	}
	if out, err := t.artisan(env, "migrate", "--force"); err != nil {
		return fmt.Errorf("migrate: %v\n%s", err, out)
	}
	// Compile every view once into the template, so instances never write
	// compiled views and never pay the compile on their first page.
	if out, err := t.artisan(env, "view:cache"); err != nil {
		return fmt.Errorf("view:cache: %v\n%s", err, out)
	}
	return nil
}

// artisan runs a console command for the template or an instance. Callers
// outside this file go through Instance.Command and its allowlist.
func (t *template) artisan(env map[string]string, args ...string) (string, error) {
	argv := append(phpArgs(), "artisan")
	argv = append(argv, args...)
	argv = append(argv, "--no-interaction")
	cmd := exec.Command(PHPBin(), argv...)
	cmd.Dir = t.repo
	cmd.Env = EnvList(env)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func phpArgs() []string {
	var args []string
	for _, kv := range phpINI {
		args = append(args, "-d", kv)
	}
	return args
}

// isolationProbe boots the console kernel, which only loads configuration,
// and prints every location the app reads from or writes to.
const isolationProbe = `
require 'vendor/autoload.php';
$app = require 'bootstrap/app.php';
$app->make(Illuminate\Contracts\Console\Kernel::class)->bootstrap();
echo json_encode([
    'storage'        => storage_path(),
    'database'       => config('database.connections.'.config('database.default').'.database'),
    'views'          => config('view.compiled'),
    'local_disk'     => config('filesystems.disks.local.root'),
    'public_disk'    => config('filesystems.disks.public.root'),
    'log'            => config('logging.channels.single.path'),
    'session_files'  => config('session.files'),
    'cache_files'    => config('cache.stores.file.path'),
    'services_cache' => $app->getCachedServicesPath(),
    'packages_cache' => $app->getCachedPackagesPath(),
    'config_cache'   => $app->getCachedConfigPath(),
    'routes_cache'   => $app->getCachedRoutesPath(),
    'events_cache'   => $app->getCachedEventsPath(),
    'temp'           => sys_get_temp_dir(),
    'config_cached'  => $app->configurationIsCached(),
    'routes_cached'  => $app->routesAreCached(),
    'mail'           => config('mail.default').'://'.config('mail.mailers.smtp.host').':'.config('mail.mailers.smtp.port'),
    'mail_url'       => config('mail.mailers.smtp.url'),
    'queue'          => config('queue.default'),
    'session'        => config('session.driver'),
    'session_conn'   => config('session.connection'),
    'cache'          => config('cache.default'),
    'env_file'       => $app->environmentFile(),
    'server_env'     => isset($_ENV['LARAVEL_STORAGE_PATH']),
]);`

// verifyIsolation fails unless every path PHP reports is inside the template
// folder, nothing cached overrides the environment, and mail, queue, session
// and cache point where the harness wants them.
func (t *template) verifyIsolation(env map[string]string) error {
	cmd := exec.Command(PHPBin(), append(phpArgs(), "-r", isolationProbe)...)
	cmd.Dir = t.repo
	cmd.Env = EnvList(env)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("isolation probe failed: %v\n%s", err, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		return fmt.Errorf("isolation probe printed %q: %v", out, err)
	}
	for _, k := range []string{"storage", "database", "views", "local_disk", "public_disk", "log", "session_files",
		"cache_files", "services_cache", "packages_cache", "config_cache", "routes_cache", "events_cache", "temp"} {
		p, _ := got[k].(string)
		if !within(strings.TrimRight(p, "/"), t.dir) {
			return fmt.Errorf("%s = %q is outside %s", k, p, t.dir)
		}
	}
	// The probe runs in the CLI, which always has the environment in
	// $_SERVER. php -S has it in $_ENV only, and only when variables_order
	// includes E; without it the server's storage_path() is the checkout's.
	if got["server_env"] != true {
		return fmt.Errorf("$_ENV has no LARAVEL_STORAGE_PATH: php -S would use the checkout's storage folder (variables_order)")
	}
	for _, k := range []string{"config_cached", "routes_cached"} {
		if got[k] != false {
			return fmt.Errorf("%s is %v: a cached file would override the environment", k, got[k])
		}
	}
	if m, _ := got["mail"].(string); !strings.HasPrefix(m, "smtp://127.0.0.1:") {
		return fmt.Errorf("mail = %q, want the local sink", m)
	}
	for k, v := range map[string]any{"queue": "sync", "session": "database", "cache": "database", "mail_url": nil, "session_conn": nil} {
		if got[k] != v {
			return fmt.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	return nil
}

// goBuildArgs builds the server with the race detector when the test binary
// has it, so `go test -race -target=go` also checks the app under test, and
// with klogparity, which leaves the scheduler off (PHP under test runs no
// schedule either).
func goBuildArgs(out string) []string {
	args := []string{"build", "-tags", "klogparity"}
	if raceEnabled {
		args = append(args, "-race")
	}
	return append(args, "-o", out, "./cmd/klog")
}
