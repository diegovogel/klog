package deploy_test

// These tests run deploy.sh as it is: real klog builds, releases served over
// https from this process, and a supervisorctl stand-in (behind a sudo
// stand-in) that starts, stops and respawns klog. They need Linux (flock,
// setsid, mv -T, /proc) and curl. CI fails without them.
//
// A machine without Go can run a compiled test binary: KLOG_DEPLOY_BINARIES
// names a folder of builds that TestDeploy_WriteBinaries made.
// KLOG_DEPLOY_SMALL_DIR names a small file system, to fill up for real.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// --- The releases -------------------------------------------------------------

// releases serves GitHub's release addresses over https.
type releases struct {
	srv *httptest.Server
	ca  string

	mu    sync.Mutex
	files map[string][]byte // "<commit>/<name>"
	hold  map[string]time.Time
	log   []string
}

func newReleases(t *testing.T) *releases {
	r := &releases{files: map[string][]byte{}, hold: map[string]time.Time{}}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		key, _ := strings.CutPrefix(rq.URL.Path, "/releases/download/go-")
		commit, _, _ := strings.Cut(key, "/")
		r.mu.Lock()
		until := r.hold[commit]
		r.mu.Unlock()
		time.Sleep(time.Until(until))
		r.mu.Lock()
		body, ok := r.files[key]
		r.log = append(r.log, key)
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, rq)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(r.srv.Close)
	r.ca = filepath.Join(t.TempDir(), "ca.pem")
	write(t, r.ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.srv.Certificate().Raw})), 0o600)
	return r
}

func sumLine(b []byte) []byte { return fmt.Appendf(nil, "%x  klog-linux-amd64\n", sha256.Sum256(b)) }

// publish makes the release of a variant.
func (r *releases) publish(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		bin := binary(t, name)
		r.set(commitOf(name), bin, sumLine(bin))
	}
}

func (r *releases) set(commit string, bin, sums []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.files[commit+"/klog-linux-amd64"], r.files[commit+"/SHA256SUMS"] = bin, sums
}

func (r *releases) remove(commit string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.files, commit+"/klog-linux-amd64")
	delete(r.files, commit+"/SHA256SUMS")
}

func (r *releases) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

// --- The server ---------------------------------------------------------------

const daemon = "daemon-1"

// The stand-ins. supervisorctl keeps one program, which a small loop respawns
// as supervisor's autorestart does, and starts it as the daemon entry does
// (README.md), through the klog link.
const (
	fakeSudo = `#!/bin/sh
[ "$1" = -n ] || { echo "sudo stand-in: not called with -n" >&2; exit 99; }
shift
[ ! -e STATE/needs-password ] || { echo "sudo: a password is required" >&2; exit 1; }
[ ! -e STATE/warns ] || echo "sudo: unable to resolve host klog-test" >&2
exec "$@"
`
	fakeSupervisorctl = `#!/bin/bash
state=STATE
echo "$*" >>"$state/calls"
pid() {
    local p
    p=$(cat "$state/pid" 2>/dev/null)
    if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then echo "$p"; else echo 0; fi
}
stop() {
    echo "$RANDOM$RANDOM" >"$state/generation"
    local p
    p=$(pid)
    if [ "$p" != 0 ]; then
        kill -TERM "$p" 2>/dev/null
        for _ in $(seq 20); do kill -0 "$p" 2>/dev/null || break; command sleep 0.1; done
        kill -KILL "$p" 2>/dev/null
    fi
    rm -f "$state/pid"
}
start() {
    local generation="$RANDOM$RANDOM"
    echo "$generation" >"$state/generation"
    setsid bash "$state/respawn" "$generation" </dev/null >/dev/null 2>&1 9>&- &
    for _ in $(seq 100); do [ "$(pid)" = 0 ] || return 0; command sleep 0.05; done
    return 7
}
[ "$2" = "DAEMON:*" ] || { echo "${2%:*}: ERROR (no such group)"; exit 4; }
case $1 in
status)
    if [ "$(pid)" = 0 ]; then echo "DAEMON:DAEMON_00   STOPPED   Not started"; exit 3; fi
    [ ! -e "$state/starting" ] || { echo "DAEMON:DAEMON_00   STARTING  "; exit 3; }
    echo "DAEMON:DAEMON_00   RUNNING   pid $(cat "$state/pid-answer" 2>/dev/null || pid), uptime 0:00:01" ;;
pid) echo "sudo: a password is required" >&2; exit 1 ;; # as Forge's sudo rules have it
stop) stop ;;
start) [ "$(pid)" != 0 ] || start ;;
restart)
    [ ! -e "$state/no-restart" ] || { echo "not allowed"; exit 1; }
    stop
    command sleep "$(cat "$state/gap" 2>/dev/null || echo 0.3)"
    # The second restart finds another database, for a test of a migration that
    # ended just before the way back.
    if [ -e "$state/database" ] && [ -e "$state/restarted" ]; then
        to=$(cat "$state/database.to")
        rm -f "$to-wal" "$to-shm"
        mv "$state/database" "$to"
    fi
    touch "$state/restarted"
    start
    command sleep "$(cat "$state/startsecs" 2>/dev/null || echo 0.2)" ;;
*) echo "unknown: $*"; exit 2 ;;
esac
`
	// On a server find cannot read other users' processes and exits 1. The order
	// is the one the processes started in, so that a klog which already ran
	// comes before the server a deploy starts.
	fakeFind = `#!/bin/sh
/usr/bin/find "$@" | sort -V
case $1 in /proc/*) exit 1 ;; esac
`
	fakeRespawn = `state=STATE
while [ "$(cat "$state/generation")" = "$1" ]; do
    env -i PATH="$PATH" GOMEMLIMIT=400MiB 'HOMEDIR/klog' --env-file='HOMEDIR/klog.env' serve >>"$state/daemon.log" 2>&1 &
    echo $! >"$state/pid"
    wait $!
    command sleep 0.1
done
`
)

type server struct {
	// realClock keeps deploy.sh's sleeps as long as they are. Without it they
	// are short and the script's clock runs ahead, so a wait of a minute takes
	// seconds; realClock is for the tests of what happens in real time.
	realClock      bool
	t              *testing.T
	home, data     string
	state, bin, ca string
	rel            *releases
	port           int
	secret         string
	private        []string // no output may hold these
	releaseWait    int
	healthWait     int
	stable         int // KLOG_HEALTH_STABLE: short, but for the test of its default
}

// values no deploy may print, beside the secret, the data folder and the port.
const (
	smtpPassword = "private-smtp-password-7Kd"
	maintainer   = "private-maintainer@klog-test.invalid"
	klogURL      = "http://private-host.klog-test.invalid"
)

func newServer(t *testing.T) *server {
	t.Helper()
	testkit.RequireTool(t, "bash", "curl", "flock", "setsid", "sha256sum", "timeout")
	root := t.TempDir()
	return newServerIn(t, filepath.Join(root, "klog"), filepath.Join(t.TempDir(), "private-data"))
}

func newServerIn(t *testing.T, home, data string) *server {
	t.Helper()
	s := &server{t: t, home: home, data: data, state: t.TempDir(), bin: t.TempDir(), rel: newReleases(t),
		releaseWait: 30, healthWait: 120, stable: 8}
	write(t, filepath.Join(s.state, "clock"), "case $0 in\n*deploy.sh)\n    unset BASH_ENV\n"+fastClock+" ;;\nesac\n", 0o600)
	s.ca = s.rel.ca
	for _, d := range []string{s.home, s.data} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.port = l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	s.secret = base64.StdEncoding.EncodeToString(key)
	s.writeEnv()
	s.private = []string{s.secret, s.data, ":" + strconv.Itoa(s.port), smtpPassword, maintainer, "private-host"}
	fill := strings.NewReplacer("STATE", s.state, "DAEMON", daemon, "HOMEDIR", s.home)
	write(t, filepath.Join(s.bin, "sudo"), fill.Replace(fakeSudo), 0o700)
	write(t, filepath.Join(s.bin, "supervisorctl"), fill.Replace(fakeSupervisorctl), 0o700)
	write(t, filepath.Join(s.bin, "find"), fakeFind, 0o700)
	write(t, filepath.Join(s.state, "respawn"), fill.Replace(fakeRespawn), 0o600)
	t.Cleanup(s.shutDown)
	return s
}

// writeEnv writes klog.env, with any setting replaced or added.
func (s *server) writeEnv(overrides ...string) {
	set := map[string]string{
		"KLOG_URL": klogURL, "KLOG_DATA_DIR": s.data, "KLOG_SECRET": s.secret,
		"KLOG_LISTEN": "127.0.0.1:" + strconv.Itoa(s.port), "KLOG_HEALTH_CHECK": "true",
		"KLOG_MAIL_TRANSPORT": "log", "KLOG_SMTP_PASSWORD": smtpPassword, "KLOG_MAINTAINER_EMAIL": maintainer,
		"KLOG_CHROMIUM_PATH": "/usr/bin/false",
	}
	for _, kv := range overrides {
		k, v, _ := strings.Cut(kv, "=")
		set[k] = v
	}
	var b strings.Builder
	for k, v := range set {
		b.WriteString(k + "=" + v + "\n")
	}
	path := filepath.Join(s.home, "klog.env")
	_ = os.Remove(path)
	write(s.t, path, b.String(), 0o600)
	if err := os.Chmod(path, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *server) shutDown() {
	cmd := exec.Command(filepath.Join(s.bin, "supervisorctl"), "stop", daemon+":*")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	_ = cmd.Run()
	for _, pid := range s.processes() {
		_ = syscall.Kill(pid.pid, syscall.SIGKILL)
	}
	if s.t.Failed() {
		for _, f := range []string{filepath.Join(s.state, "daemon.log"), filepath.Join(s.home, "deploy.log")} {
			if b, err := os.ReadFile(f); err == nil {
				s.t.Logf("%s:\n%s", f, tail(string(b), 3000))
			}
		}
	}
}

func tail(s string, n int) string { return s[max(0, len(s)-n):] }

type process struct {
	pid    int
	binary string // the name in releases/
}

// processes are the klog servers of this server, by /proc.
func (s *server) processes() []process {
	entries, _ := os.ReadDir("/proc")
	var out []process
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + e.Name() + "/cmdline")
		if err != nil || !bytes.HasSuffix(cmdline, []byte("\x00--env-file="+s.home+"/klog.env\x00serve\x00")) {
			continue
		}
		exe, err := os.Readlink("/proc/" + e.Name() + "/exe")
		if err != nil || filepath.Base(exe) == "env" {
			continue
		}
		out = append(out, process{pid, filepath.Base(strings.TrimSuffix(exe, " (deleted)"))})
	}
	return out
}

// command is deploy.sh for one commit, as the Forge script runs it.
func (s *server) command(commit string, extra ...string) *exec.Cmd {
	script, err := filepath.Abs("deploy.sh")
	if err != nil {
		s.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	s.t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "bash", script)
	// The KLOG_ names are deploy.sh's own, and FORGE_DEPLOY_COMMIT a label:
	// klog must see none of them.
	cmd.Env = append([]string{
		"PATH=" + s.bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + s.state,
		"CURL_CA_BUNDLE=" + s.ca, "FORGE_DEPLOY_COMMIT=a label, not a commit",
		"KLOG_HOME=" + s.home, "KLOG_DAEMON=" + daemon, "KLOG_COMMIT=" + commit,
		"KLOG_RELEASES=" + s.rel.srv.URL + "/releases/download",
		"KLOG_RELEASE_WAIT=" + strconv.Itoa(s.releaseWait), "KLOG_HEALTH_WAIT=" + strconv.Itoa(s.healthWait),
		"KLOG_HEALTH_STABLE=" + strconv.Itoa(s.stable),
	}, extra...)
	if !s.realClock && !slices.ContainsFunc(extra, func(kv string) bool { return strings.HasPrefix(kv, "BASH_ENV=") }) {
		cmd.Env = append(cmd.Env, "BASH_ENV="+filepath.Join(s.state, "clock"))
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

// deploy runs it for a variant and returns its output and whether it passed.
func (s *server) deploy(name string, extra ...string) (string, bool) {
	s.t.Helper()
	return s.run(s.command(commitOf(name), extra...))
}

func (s *server) run(cmd *exec.Cmd) (string, bool) {
	s.t.Helper()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatalf("deploy.sh: %v\n%s", err, out)
	}
	if exit != nil && exit.ExitCode() != 1 {
		s.t.Errorf("exit %v, want 0 or 1\n%s", exit, out)
	}
	s.checkPrivate(string(out))
	return string(out), err == nil
}

func (s *server) checkPrivate(out string) {
	s.t.Helper()
	for _, v := range s.private {
		if strings.Contains(out, v) {
			s.t.Errorf("the output holds the private value %q:\n%s", v, out)
		}
	}
}

// ok deploys a variant and requires it to be the running server afterwards.
func (s *server) ok(name string, extra ...string) string {
	s.t.Helper()
	out, passed := s.deploy(name, extra...)
	if !passed {
		s.t.Fatalf("deploy of %s failed:\n%s", name, out)
	}
	if strings.Contains(out, "FAILED") {
		s.t.Errorf("a good deploy says that something failed:\n%s", out)
	}
	s.wantRunning(name)
	s.wantLink("klog", name)
	s.wantLink("good", name)
	return out
}

// fails deploys a variant and requires a failure that says each of want.
func (s *server) fails(name string, want ...string) string {
	s.t.Helper()
	out, passed := s.deploy(name)
	if passed {
		s.t.Fatalf("deploy of %s passed:\n%s", name, out)
	}
	wantAll(s.t, out, want...)
	return out
}

func wantAll(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in the output:\n%s", w, out)
		}
	}
}

func (s *server) pid() int {
	ps := s.processes()
	if len(ps) != 1 {
		return 0
	}
	return ps[0].pid
}

func (s *server) wantRunning(name string) {
	s.t.Helper()
	ps := s.processes()
	if len(ps) != 1 || ps[0].binary != commitOf(name) {
		s.t.Fatalf("running %v, want one server of %s (%s)", ps, name, commitOf(name))
	}
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/up", s.port))
	if err != nil {
		s.t.Fatalf("/up: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		s.t.Fatalf("/up: %d", res.StatusCode)
	}
}

func (s *server) link(link string) string {
	to, err := os.Readlink(filepath.Join(s.home, link))
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(to, "releases/")
}

func (s *server) wantLink(link, name string) {
	s.t.Helper()
	want := ""
	if name != "" {
		want = commitOf(name)
	}
	if got := s.link(link); got != want {
		s.t.Errorf("the %s link names %q, want %q (%s)", link, got, want, name)
	}
}

func (s *server) glob(pattern string) []string {
	s.t.Helper()
	found, err := filepath.Glob(filepath.Join(s.home, pattern))
	if err != nil {
		s.t.Fatal(err)
	}
	slices.Sort(found)
	return found
}

func (s *server) backups() []string { return s.glob("backups/before-*.sqlite") }

// wantUnchanged requires that a failed deploy left the server running a, as
// before, and nothing half done.
func (s *server) wantUnchanged(out string, pid int) {
	s.t.Helper()
	wantAll(s.t, out, "(nothing was changed)")
	s.wantRunning("a")
	s.wantLink("klog", "a")
	s.wantLink("good", "a")
	if got := s.pid(); got != pid {
		s.t.Errorf("the server was restarted: pid %d, was %d", got, pid)
	}
	if left := s.glob("releases/*.partial*"); len(left) != 0 {
		s.t.Errorf("left behind: %v", left)
	}
}

// running is a server with a already deployed.
func running(t *testing.T, names ...string) *server {
	t.Helper()
	s := newServer(t)
	s.rel.publish(t, append([]string{"a"}, names...)...)
	s.ok("a")
	return s
}

// --- Good deploys -------------------------------------------------------------

func TestDeploy_First(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.realClock, s.healthWait = true, 30
	// supervisorctl comes back only after supervisor's startsecs, long after
	// the deploy, and must not hold the lock meanwhile.
	write(t, filepath.Join(s.state, "startsecs"), "30", 0o600)
	s.rel.publish(t, "a")
	out := s.ok("a")
	wantAll(t, out, "deploy: commit "+commitOf("a"), "deploy: ok: "+commitOf("a")+" is running")
	if b := s.backups(); len(b) != 0 {
		t.Errorf("a backup of a database that did not exist: %v", b)
	}
	// The backups folder is made, and private.
	info, err := os.Stat(filepath.Join(s.home, "backups"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("backups: %v %v, want a folder of mode 0700", info, err)
	}
	// Another account cannot open the lock file, and so cannot hold it.
	if info, err := os.Stat(filepath.Join(s.home, "deploy.lock")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("deploy.lock: %v %v, want mode 0600", info, err)
	}
	// Neither klog nor supervisorctl's child kept the lock.
	f, err := os.Open(filepath.Join(s.home, "deploy.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Errorf("the lock is still held after the deploy: %v", err)
	}
}

func TestDeploy_SwitchBacksUpFirst(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.realClock, s.healthWait = true, 30
	old := s.pid()
	s.ok("b")
	if s.pid() == old {
		t.Error("the server was not restarted")
	}
	b := s.backups()
	if len(b) != 1 || !strings.Contains(b[0], "before-"+commitOf("b")+"-") {
		t.Fatalf("backups %v, want one of before b", b)
	}
	if v, err := store.SchemaVersion(context.Background(), b[0], sqlite.Default); err != nil || v != 1 {
		t.Errorf("the backup: schema %d, %v", v, err)
	}
}

func TestDeploy_SameCommitTwice(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.ok("b")
	old, downloads := s.pid(), len(s.rel.requests())
	out := s.ok("b")
	wantAll(t, out, "the binary is already here")
	if s.pid() == old {
		t.Error("the second deploy did not restart the server")
	}
	if len(s.rel.requests()) != downloads {
		t.Errorf("downloaded again: %v", s.rel.requests()[downloads:])
	}
	if len(s.backups()) != 2 {
		t.Errorf("backups %v: want one before every restart", s.backups())
	}
}

// A deploy cut off between moving the link and the restart leaves the old
// server running under a link that names the new one. The next deploy still
// copies the database first: what was written since is in no older copy.
func TestDeploy_BacksUpWhenTheLinkHasAlreadyMoved(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.ok("b")
	link := filepath.Join(s.home, "klog")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("releases/"+commitOf("a"), link); err != nil {
		t.Fatal(err)
	}
	s.wantRunning("b")
	before := len(s.backups())
	s.ok("a")
	if got := len(s.backups()); got != before+1 {
		t.Errorf("backups %v, want one more than %d", s.backups(), before)
	}
}

// Maintenance mode answers 503 on the sign-in page, and a deploy still passes.
func TestDeploy_InMaintenance(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	write(t, filepath.Join(s.data, "maintenance"), "", 0o600)
	s.ok("b")
}

// sudo may warn and still answer.
func TestDeploy_SudoWarns(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	write(t, filepath.Join(s.state, "warns"), "", 0o600)
	s.ok("b")
}

// Redeploying an old commit is the way back, and needs no release once its
// binary is here.
func TestDeploy_OldCommitAgain(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.ok("b")
	s.rel.remove(commitOf("a"))
	s.ok("a")
}

func TestDeploy_WaitsForTheRelease(t *testing.T) {
	t.Parallel()
	s := running(t)
	s.realClock, s.healthWait = true, 30
	bin := binary(t, "b")
	timer := time.AfterFunc(4*time.Second, func() { s.rel.set(commitOf("b"), bin, sumLine(bin)) })
	defer timer.Stop()
	s.ok("b")
}

func TestDeploy_Demo(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.writeEnv("KLOG_DEMO=true")
	s.realClock, s.healthWait = true, 90
	s.rel.publish(t, "a", "b")
	s.ok("a")
	s.ok("b")
	if b := s.backups(); len(b) != 1 {
		t.Errorf("the demo is backed up like any other server: %v", b)
	}
}

func TestDeploy_InstallOnly(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.rel.publish(t, "a", "b")
	out, ok := s.deploy("a", "KLOG_INSTALL_ONLY=true", "KLOG_DAEMON=")
	if !ok {
		t.Fatalf("install failed:\n%s", out)
	}
	wantAll(t, out, "Nothing was started")
	s.wantLink("klog", "a")
	s.wantLink("good", "")
	if _, err := os.Stat(filepath.Join(s.state, "calls")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("supervisorctl was called: %v", err)
	}
	out, ok = s.deploy("b", "KLOG_INSTALL_ONLY=true")
	if ok {
		t.Fatalf("a second install passed:\n%s", out)
	}
	wantAll(t, out, "is for a server with no klog yet", "(nothing was changed)")
	s.wantLink("klog", "a")
	// The first deploy after it can go back to what was installed.
	s.ok("b")
}

// --- Failures that change nothing ---------------------------------------------

func TestDeploy_BadReleaseChangesNothing(t *testing.T) {
	t.Parallel()
	s := running(t)
	pid := s.pid()
	s.releaseWait = 3
	b := binary(t, "b")
	for _, c := range []struct {
		name      string
		bin, sums []byte
		want      string
	}{
		{"no release", nil, nil, "no release go-" + commitOf("b")},
		{"a wrong checksum", b, sumLine([]byte("other")), "does not match SHA256SUMS"},
		{"a truncated binary", b[:len(b)/2], sumLine(b), "does not match SHA256SUMS"},
		{"a truncated SHA256SUMS", b, sumLine(b)[:40], "has no checksum"},
		{"a release of a truncated file", b[:len(b)/2], sumLine(b[:len(b)/2]), "the binary does not run"},
		{"the binary of another commit", binary(t, "c"), sumLine(binary(t, "c")), "not the one of commit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s.t = t
			s.rel.remove(commitOf("b"))
			if c.sums != nil {
				s.rel.set(commitOf("b"), c.bin, c.sums)
			}
			out := s.fails("b", c.want)
			s.wantUnchanged(out, pid)
			if _, err := os.Stat(filepath.Join(s.home, "releases", commitOf("b"))); err == nil {
				t.Error("the refused binary has the name of a checked one")
			}
		})
	}
}

// A binary kept from an earlier deploy that has been damaged, and what a cut
// off download left, are not used.
func TestDeploy_DamagedAndLeftoverFiles(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.ok("b")
	a := filepath.Join(s.home, "releases", commitOf("a"))
	if err := os.Truncate(a, 1000); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(s.home, "releases", commitOf("c")+".partial")
	write(t, stale, "half a download", 0o600)
	s.ok("a")
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the stale .partial is still there: %v", err)
	}
}

func TestDeploy_BadSettingsChangeNothing(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	pid := s.pid()
	env := filepath.Join(s.home, "klog.env")
	for _, c := range []struct {
		name   string
		breaks func()
		want   []string
	}{
		{"a bad value", func() { s.writeEnv("KLOG_SECRET=" + s.secret[:20]) }, []string{"klog refuses", "KLOG_SECRET"}},
		{"a value the message would quote", func() { s.writeEnv("KLOG_DATA_DIR=" + s.data + "/absent") },
			[]string{"klog refuses", "KLOG_DATA_DIR"}},
		{"readable by others", func() { s.writeEnv(); chmod(t, env, 0o644) }, []string{"chmod 600"}},
		// As a file of another user would be, for the user who deploys.
		{"not readable", func() { s.writeEnv(); chmod(t, env, 0) }, []string{"klog refuses", "permission denied"}},
		{"no health check", func() { s.writeEnv("KLOG_HEALTH_CHECK=false") }, []string{"set KLOG_HEALTH_CHECK=true"}},
		// Not a KLOG_ name, as one that belongs in the daemon command.
		{"an unknown name", func() { s.writeEnv("GOMEMLIMIT=400MiB") },
			[]string{"klog refuses", "GOMEMLIMIT: unknown setting"}},
		{"missing", func() { _ = os.Remove(env) }, []string{"there is no"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "not readable" && os.Getuid() == 0 {
				t.Skip("root reads any file")
			}
			s.t = t
			c.breaks()
			defer s.writeEnv()
			out := s.fails("b", c.want...)
			s.wantUnchanged(out, pid)
			// The command it says to run is one that can be run.
			if _, after, found := strings.Cut(out, "(run: "); found {
				binary, _, _ := strings.Cut(after, " --env-file=")
				if _, err := os.Stat(binary); err != nil {
					t.Errorf("it says to run %s: %v", binary, err)
				}
			}
		})
	}
}

func TestDeploy_SupervisorRefusals(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	pid := s.pid()
	password := filepath.Join(s.state, "needs-password")
	write(t, password, "", 0o600)
	s.wantUnchanged(s.fails("b", "a password is required"), pid)
	_ = os.Remove(password)
	// The daemon runs another program, or as another user.
	answer := filepath.Join(s.state, "pid-answer")
	write(t, answer, "1", 0o600)
	s.wantUnchanged(s.fails("b", "daemon-1 runs something else", "(process 1)"), pid)
	_ = os.Remove(answer)
	for want, daemon := range map[string]string{"set KLOG_DAEMON": "", "exactly one process for other": "other"} {
		out, ok := s.deploy("b", "KLOG_DAEMON="+daemon)
		if ok {
			t.Fatalf("passed:\n%s", out)
		}
		wantAll(t, out, want)
		s.wantUnchanged(out, pid)
	}
}

// Supervisor names no pid while a server is within its start seconds.
func TestDeploy_WhileTheDaemonIsStarting(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	write(t, filepath.Join(s.state, "starting"), "", 0o600)
	s.ok("b")
}

// A klog that somebody typed runs the same file as the server.
func TestDeploy_AnotherKlogIsNotTheServer(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	in, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	typed := exec.Command(filepath.Join(s.home, "klog"), "--env-file="+filepath.Join(s.home, "klog.env"),
		"user", "create") // waits for a name
	typed.Env, typed.Stdin = []string{"PATH=" + os.Getenv("PATH")}, in
	if err := typed.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- typed.Wait() }()
	s.ok("b")
	select {
	case err := <-ended:
		t.Fatalf("the typed klog ended before the deploy did: %v", err)
	default:
		_ = typed.Process.Kill()
		<-ended
	}
}

// The process supervisorctl names may have ended when it is looked at, as one
// of a klog that keeps ending does: that deploy, the repair, goes on.
func TestDeploy_ProcessEndedSinceItWasAsked(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	write(t, filepath.Join(s.state, "pid-answer"), "999999999", 0o600)
	s.ok("b")
}

// sudo or supervisor may allow the question and refuse the restart: the old
// server never stops, and a deploy of the same commit must not call that a
// restart.
func TestDeploy_RestartRefused(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.healthWait = 20
	pid := s.pid()
	write(t, filepath.Join(s.state, "no-restart"), "", 0o600)
	for _, name := range []string{"b", "a"} {
		s.fails(name, "supervisor did not restart "+daemon, "sudo -n supervisorctl restart 'daemon-1:*'")
		s.wantRunning("a")
		s.wantLink("klog", "a")
		s.wantLink("good", "a")
		if got := s.pid(); got != pid {
			t.Errorf("pid %d, was %d", got, pid)
		}
	}
}

func TestDeploy_NoBackupNoSwitch(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	pid := s.pid()
	dir := filepath.Join(s.home, "backups")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	// A file where the folder should be: root can write anywhere else.
	write(t, dir, "", 0o600)
	s.wantUnchanged(s.fails("b", "cannot make"), pid)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	// A folder that cannot be written.
	if os.Getuid() != 0 {
		if err := os.Mkdir(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		s.wantUnchanged(s.fails("b", "the database backup failed"), pid)
		chmod(t, dir, 0o700)
	}
	// A database that cannot be read.
	db := filepath.Join(s.data, "klog.sqlite")
	moved := s.data + "/moved"
	s.supervisorctl("stop")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Rename(db+suffix, moved+suffix)
	}
	write(t, db, strings.Repeat("not a database ", 100), 0o600)
	out := s.fails("b", "(nothing was changed)")
	wantAll(t, out, "cannot read the database's schema")
	s.wantLink("klog", "a")
}

// A write that fails partway through the download, as on a full disk: ulimit
// stops any file at 1 MiB.
func TestDeploy_DownloadThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	pid := s.pid()
	cmd := s.command(commitOf("b"))
	cmd.Args = []string{"bash", "-c", `ulimit -f 1024 && trap '' XFSZ && exec bash "$0"`, cmd.Args[1]}
	out, ok := s.run(cmd)
	if ok {
		t.Fatalf("passed:\n%s", out)
	}
	wantAll(t, out, "the download failed")
	s.wantUnchanged(out, pid)
}

// The real thing, on a small file system (KLOG_DEPLOY_SMALL_DIR): no room for
// the download, then room for it and none for the backup.
func TestDeploy_FullDisk(t *testing.T) {
	small := os.Getenv("KLOG_DEPLOY_SMALL_DIR")
	if small == "" {
		t.Skip("KLOG_DEPLOY_SMALL_DIR is not set")
	}
	testkit.RequireTool(t, "curl")
	s := newServerIn(t, filepath.Join(small, "klog"), filepath.Join(small, "private-data"))
	t.Cleanup(func() { s.shutDown(); _ = os.RemoveAll(s.home); _ = os.RemoveAll(s.data) })
	s.rel.publish(t, "a", "b")
	s.ok("a")
	pid := s.pid()
	size := int64(len(binary(t, "b")))
	for name, c := range map[string]struct {
		free int64
		want string
	}{
		"no room for the download": {size / 2, "the download failed"},
		"no room for the backup":   {size + 16<<10, "the database backup failed"},
	} {
		t.Run(name, func(t *testing.T) {
			s.t = t
			_ = os.Remove(filepath.Join(s.home, "releases", commitOf("b")))
			filler := filepath.Join(small, "filler")
			defer os.Remove(filler)
			var st syscall.Statfs_t
			if err := syscall.Statfs(small, &st); err != nil {
				t.Fatal(err)
			}
			write(t, filler, strings.Repeat("x", int(int64(st.Bavail)*int64(st.Bsize)-c.free)), 0o600)
			s.wantUnchanged(s.fails("b", c.want), pid)
			if len(s.backups()) != 0 {
				t.Errorf("a partial backup has a backup's name: %v", s.backups())
			}
		})
	}
	s.t = t
	s.ok("b")
}

func TestDeploy_TooLateToSwitch(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	pid := s.pid()
	env := filepath.Join(s.state, "late")
	// One second past 330: Forge's 10 minutes, kept to 540 s, less the 120 s of
	// the health wait and the 90 s of the way back.
	write(t, env, "case $0 in *deploy.sh) unset BASH_ENV; SECONDS=331 ;; esac\n", 0o600)
	out, ok := s.deploy("b", "BASH_ENV="+env)
	if ok {
		t.Fatalf("passed:\n%s", out)
	}
	wantAll(t, out, "too little time is left")
	s.wantUnchanged(out, pid)
}

// --- Unhealthy servers ----------------------------------------------------------

func TestDeploy_UnhealthyGoesBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, what string
	}{
		{"dies", "ends at start"},
		{"hangs", "runs and never listens"},
		// Answers for longer than five probes take, over and over: only the
		// process id tells.
		{"crashes", "serves, then ends again and again"},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			s := running(t, c.name)
			s.healthWait = 40
			if c.name == "crashes" {
				s.realClock, s.healthWait = true, 30
			}
			out := s.fails(c.name, commitOf(c.name)+" was not healthy",
				commitOf("a")+" is running again")
			if strings.Contains(out, "(nothing was changed)") {
				t.Errorf("it switched, and says nothing was changed:\n%s", out)
			}
			s.wantRunning("a")
			s.wantLink("klog", "a")
			s.wantLink("good", "a")
			if len(s.backups()) != 1 {
				t.Errorf("backups %v, want one", s.backups())
			}
		})
	}
}

func TestDeploy_UnhealthyWithNothingToGoBackTo(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.rel.publish(t, "dies")
	s.fails("dies", "there is no earlier binary to go back to")
	s.wantLink("klog", "dies")
	s.wantLink("good", "")
}

// A server that ends before the daemon's start seconds are over is left stopped
// by supervisor, so a deploy does not call it healthy: the default stable time.
func TestDeploy_EndsBeforeItIsStable(t *testing.T) {
	t.Parallel()
	s := running(t, "crashes-soon")
	s.healthWait = 100
	out, passed := s.deploy("crashes-soon", "KLOG_HEALTH_STABLE=")
	if passed {
		t.Fatalf("passed:\n%s", out)
	}
	wantAll(t, out, commitOf("crashes-soon")+" was not healthy", commitOf("a")+" is running again")
	s.wantRunning("a")
	s.wantLink("good", "a")
}

// A database newer than the binary: nothing is changed.
func TestDeploy_OlderThanTheDatabase(t *testing.T) {
	t.Parallel()
	s := running(t, "schema2", "b")
	s.ok("schema2")
	pid := s.pid()
	// The backup it names is the one of before the migration.
	out := s.fails("b", "the database is at schema 2", "knows only 1", "(nothing was changed)",
		"ln -sfn releases/"+commitOf("b"), "b=backups/before-"+commitOf("schema2")+"-s1-")
	s.wantRunning("schema2")
	s.wantLink("klog", "schema2")
	if s.pid() != pid {
		t.Errorf("the server was restarted:\n%s", out)
	}
}

// The new binary migrated and is not healthy: the earlier one cannot run, so
// klog is left stopped, and the commands printed put the earlier state back.
// Also after further failed deploys, which copy the migrated database.
func TestDeploy_UnhealthyAfterMigrating(t *testing.T) {
	t.Parallel()
	// A folder name that the printed commands have to quote.
	s := newServerIn(t, filepath.Join(t.TempDir(), "my klog $x"), filepath.Join(t.TempDir(), "private-data"))
	s.healthWait = 30
	s.rel.publish(t, "a", "schema2-dies", "schema2-dies-again")
	s.ok("a")
	before := "b=backups/before-" + commitOf("schema2-dies") + "-s1-"
	out := s.fails("schema2-dies", "the database is now at schema 2", "klog is left stopped",
		"sudo -n supervisorctl stop 'daemon-1:*'", before)
	if ps := s.processes(); len(ps) != 0 {
		t.Errorf("still running: %v", ps)
	}
	s.wantLink("klog", "schema2-dies")
	s.wantLink("good", "a")
	if strings.Contains(out, "going back to") {
		t.Errorf("it started a binary that the database is too new for:\n%s", out)
	}

	// The same commit again, then another attempt: each copies the database as
	// it is now, and both still name the copy of before the migration.
	s.fails("schema2-dies", "klog is left stopped", before)
	out = s.fails("schema2-dies-again", "klog is left stopped", before)
	if b := s.backups(); len(b) != 3 {
		t.Errorf("backups %v, want three", b)
	}

	var steps []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "    "); ok {
			steps = append(steps, rest)
		}
	}
	// A -wal file of the database that is put aside must not stay beside the
	// copy that takes its place.
	write(t, filepath.Join(s.data, "klog.sqlite-wal"), "left over", 0o600)
	restore := exec.Command("bash", "-euc", strings.Join(steps, "\n"))
	restore.Env = []string{"PATH=" + s.bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	if o, err := restore.CombinedOutput(); err != nil {
		t.Fatalf("the printed steps: %v\n%s\n%s", err, strings.Join(steps, "\n"), o)
	}
	for range 50 {
		if s.pid() != 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	s.wantRunning("a")
	s.wantLink("klog", "a")
	if v, err := store.SchemaVersion(context.Background(), filepath.Join(s.data, "klog.sqlite"), sqlite.Default); err != nil || v != 1 {
		t.Errorf("after the restore: schema %d, %v", v, err)
	}
	aside, err := filepath.Glob(filepath.Join(s.data, "replaced-*", "klog.sqlite-wal"))
	if err != nil || len(aside) != 1 || string(read(t, aside[0])) != "left over" {
		t.Errorf("the -wal file was not put aside: %v %v", aside, err)
	}
}

// No backup to name: the commands do nothing until one is filled in.
func TestDeploy_RestoreStepsWithoutABackup(t *testing.T) {
	t.Parallel()
	s := running(t, "schema2", "b")
	s.ok("schema2")
	for _, b := range s.backups() {
		if err := os.Remove(b); err != nil {
			t.Fatal(err)
		}
	}
	out := s.fails("b", "No backup of a deploy fits", "b=backups/BACKUP ")
	var steps []string
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "    "); ok {
			steps = append(steps, rest)
		}
	}
	calls := filepath.Join(s.state, "calls")
	asked := len(read(t, calls))
	restore := exec.Command("bash", "-c", strings.Join(steps, "\n"))
	restore.Env = []string{"PATH=" + s.bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	if o, err := restore.CombinedOutput(); err == nil {
		t.Errorf("the steps ran without a backup:\n%s", o)
	}
	if len(read(t, calls)) != asked {
		t.Error("they asked supervisor for something first")
	}
	s.wantRunning("schema2")
}

// A server that cannot draw its sign-in page answers /up all the same.
func TestDeploy_SignInPageFails(t *testing.T) {
	t.Parallel()
	s := running(t, "nologin")
	s.healthWait = 40
	s.fails("nologin", commitOf("nologin")+" was not healthy", "klog is left stopped")
	s.wantLink("good", "a")
}

// A sign-in page that answers 503 passes only in a maintenance mode that was on
// before the deploy.
func TestDeploy_MaintenanceTheNewServerTurnedOn(t *testing.T) {
	t.Parallel()
	s := running(t, "maintenance")
	s.healthWait = 30
	s.fails("maintenance", commitOf("maintenance")+" was not healthy")
	s.wantLink("good", "a")
}

// A deploy cut off while it waited for the new server leaves that server running
// and "good" at the one before. The next deploy that fails goes back to the
// newer one: the older one cannot use the database that one has migrated.
func TestDeploy_CutOffInTheHealthWait(t *testing.T) {
	t.Parallel()
	s := running(t, "schema2", "schema2-dies")
	s.realClock, s.healthWait = true, 30
	cmd := s.command(commitOf("schema2"))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	up := fmt.Sprintf("http://127.0.0.1:%d/up", s.port)
	client := &http.Client{Timeout: time.Second}
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if ps := s.processes(); len(ps) == 1 && ps[0].binary == commitOf("schema2") {
			if res, err := client.Get(up); err == nil {
				res.Body.Close()
				break
			}
		}
		if time.Now().After(end) {
			t.Fatalf("the new server did not answer:\n%s", &out)
		}
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	s.settle()
	s.wantRunning("schema2")
	s.wantLink("good", "a")

	s.realClock = false
	s.fails("schema2-dies", "watching it for", "going back to "+commitOf("schema2"),
		commitOf("schema2")+" is running again")
	s.wantRunning("schema2")
	s.wantLink("klog", "schema2")
	s.wantLink("good", "schema2")
}

// Whoever reads the output may go away once klog has been restarted. The way
// back runs all the same.
func TestDeploy_OutputGoesAway(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		hangUp bool
	}{
		{"the reader of a pipe ends", false},
		{"the terminal goes away", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := running(t, "dies")
			s.healthWait = 30
			cmd := s.command(commitOf("dies"))
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			cmd.Stdout, cmd.Stderr = w, w
			err = cmd.Start()
			w.Close()
			if err != nil {
				t.Fatal(err)
			}
			lines := bufio.NewScanner(r)
			for lines.Scan() && !strings.Contains(lines.Text(), "restarting") {
			}
			if c.hangUp {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
				_, _ = io.Copy(io.Discard, r)
			} else {
				r.Close()
			}
			var exit *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Errorf("deploy.sh: %v, want exit 1", err)
			}
			s.settle()
			s.wantRunning("a")
			s.wantLink("klog", "a")
		})
	}
}

// klog.env with a setting that only the new release knows: the earlier binary
// refuses the file, so there is no way back, and the deploy says why.
func TestDeploy_EarlierBinaryRefusesTheSettings(t *testing.T) {
	t.Parallel()
	s := running(t, "newer-dies", "newer-schema2-dies")
	s.healthWait = 30
	s.writeEnv("KLOG_DEPLOYTEST=1")
	why := "KLOG_DEPLOYTEST: unknown setting"
	s.fails("newer-dies", "warning: there is no way back", commitOf("a")+" refuses it: "+why,
		"neither "+commitOf("newer-dies")+" nor "+commitOf("a"), "refuses klog.env: "+why)
	s.fails("newer-schema2-dies", "klog is left stopped",
		"First take out of "+filepath.Join(s.home, "klog.env")+" what "+commitOf("a")+" refuses: "+why)
}

// A migration that commits after the script has looked at the schema, and
// before the restart stops the new server: the earlier binary then refuses to
// start, and klog is left stopped with the steps.
func TestDeploy_MigratedWhileGoingBack(t *testing.T) {
	t.Parallel()
	s := running(t, "dies")
	s.nextDatabase()
	write(t, filepath.Join(s.state, "database.to"), filepath.Join(s.data, "klog.sqlite"), 0o600)
	_ = os.Remove(filepath.Join(s.state, "restarted"))
	s.healthWait = 30
	s.fails("dies", "going back to "+commitOf("a"), "the database is now at schema 2", "klog is left stopped")
	s.wantLink("klog", "dies")
	if ps := s.processes(); len(ps) != 0 {
		t.Errorf("still running: %v", ps)
	}
}

// A migration that commits between the look at the schema and the backup: the
// copy would be named for a schema it does not have.
func TestDeploy_MigratedDuringTheBackup(t *testing.T) {
	t.Parallel()
	s := running(t, "schema2")
	next, db := s.nextDatabase(), filepath.Join(s.data, "klog.sqlite")
	s.supervisorctl("stop")
	before := s.backups()
	timeout, err := exec.LookPath("timeout")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(s.bin, "timeout"), `#!/bin/sh
case " $* " in *" backup "*) [ ! -e "`+next+`" ] || mv "`+next+`" "`+db+`" ;; esac
exec `+timeout+` "$@"
`, 0o700)
	s.fails("schema2", "schema changed while it was copied", "nothing was changed")
	if _, err := os.Stat(next); err == nil {
		t.Fatal("the database was not migrated during the backup")
	}
	s.wantLink("klog", "a")
	if b := s.backups(); !slices.Equal(b, before) {
		t.Errorf("backups %v, want %v", b, before)
	}
}

// nextDatabase makes a copy of the database as a newer schema would leave it,
// and returns its path.
func (s *server) nextDatabase() string {
	t := s.t
	t.Helper()
	next := filepath.Join(s.state, "database")
	db := filepath.Join(s.data, "klog.sqlite")
	if err := store.Backup(context.Background(), sqlite.Default, db, next); err != nil {
		t.Fatal(err)
	}
	dsn, err := sqlite.Default.DSN(next, sqlite.Write)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sqlite.Default.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("INSERT INTO schema_versions (version, applied_at) VALUES (2, 0)"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	return next
}

// --- Two deploys ------------------------------------------------------------------

func TestDeploy_TwoAtOnce(t *testing.T) {
	t.Parallel()
	s := running(t, "b", "c")
	s.realClock, s.healthWait = true, 30
	s.rel.mu.Lock()
	s.rel.hold[commitOf("b")] = time.Now().Add(3 * time.Second)
	s.rel.mu.Unlock()
	before := len(s.rel.requests())
	var first, second bytes.Buffer
	one, two := s.command(commitOf("b")), s.command(commitOf("c"))
	one.Stdout, one.Stderr, two.Stdout, two.Stderr = &first, &first, &second, &second
	if err := one.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := two.Start(); err != nil {
		t.Fatal(err)
	}
	err1, err2 := one.Wait(), two.Wait()
	if err1 != nil || err2 != nil {
		t.Fatalf("%v, %v\n%s\n%s", err1, err2, &first, &second)
	}
	wantAll(t, second.String(), "another deploy is running")
	got := s.rel.requests()[before:]
	want := []string{commitOf("b") + "/SHA256SUMS", commitOf("b") + "/klog-linux-amd64",
		commitOf("c") + "/SHA256SUMS", commitOf("c") + "/klog-linux-amd64"}
	if !slices.Equal(got, want) {
		t.Errorf("requests %v, want the second deploy's after the first's", got)
	}
	s.wantRunning("c")
}

func TestDeploy_LockHeld(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	s.releaseWait = 3
	pid := s.pid()
	f, err := os.Open(filepath.Join(s.home, "deploy.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	s.wantUnchanged(s.fails("b", "another deploy still holds"), pid)
}

// --- What is kept --------------------------------------------------------------

func TestDeploy_KeepsFiveBackupsAndBinaries(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	old := func(sha, schema string, second int) string {
		name := fmt.Sprintf("before-%s-s%s-20200101T00000%dZ.sqlite", sha, schema, second)
		write(t, filepath.Join(s.home, "backups", name), "", 0o600)
		return name
	}
	var want []string
	for i := range 6 {
		// Old names whose order by name is not their order by time.
		sha := strings.Repeat(strconv.Itoa(6-i), 40)
		name := old(sha, "1", i)
		if i >= 2 {
			want = append(want, name)
		}
		// Binaries downloaded after the running one was last good.
		binary := filepath.Join(s.home, "releases", sha)
		write(t, binary, "", 0o700)
		write(t, binary+".sha256", "", 0o600)
		at := time.Date(2099, 1, 1, 0, 0, i, 0, time.UTC)
		if err := os.Chtimes(binary, at, at); err != nil {
			t.Fatal(err)
		}
	}
	// The newest of its schema stays, however old: the way back from a migration.
	want = append(want, old(strings.Repeat("7", 40), "0", 1))
	old(strings.Repeat("8", 40), "0", 0)
	manual := "before-the-summer.sqlite"
	write(t, filepath.Join(s.home, "backups", manual), "", 0o600)
	s.ok("b")

	var kept []string
	made := 0
	for _, b := range s.backups() {
		switch name := filepath.Base(b); {
		case strings.HasPrefix(name, "before-"+commitOf("b")+"-s1-"):
			made++
		case name != manual:
			kept = append(kept, name)
		}
	}
	// The one just made and the four newest old ones, and the schema 0 one.
	slices.Sort(want)
	if made != 1 || !slices.Equal(kept, want) {
		t.Errorf("backups kept %v (and %d new), want %v", kept, made, want)
	}
	if _, err := os.Stat(filepath.Join(s.home, "backups", manual)); err != nil {
		t.Errorf("a backup the deploy did not name: %v", err)
	}
	var binaries []string
	for _, f := range s.glob("releases/*") {
		if !strings.HasSuffix(f, ".sha256") {
			binaries = append(binaries, filepath.Base(f))
		}
	}
	// The five newest, b that the links name, and a, which this deploy would
	// have gone back to.
	wantKept := []string{commitOf("a"), commitOf("b")}
	for i := 1; i <= 5; i++ {
		wantKept = append(wantKept, strings.Repeat(strconv.Itoa(i), 40))
	}
	slices.Sort(wantKept)
	if !slices.Equal(binaries, wantKept) {
		t.Errorf("binaries %v, want %v", binaries, wantKept)
	}
}

// Backups with later times than now (a clock that was set back) do not take the
// place of the one just made.
func TestDeploy_KeepsTheBackupItMade(t *testing.T) {
	t.Parallel()
	s := running(t, "b")
	for i := range 6 {
		name := fmt.Sprintf("before-%s-s1-20990101T00000%dZ.sqlite", strings.Repeat("1", 40), i)
		write(t, filepath.Join(s.home, "backups", name), "", 0o600)
	}
	s.ok("b")
	if !slices.ContainsFunc(s.backups(), func(b string) bool {
		return strings.HasPrefix(filepath.Base(b), "before-"+commitOf("b"))
	}) {
		t.Errorf("the backup just made is gone: %v", s.backups())
	}
}

// --- Killed ----------------------------------------------------------------------

// fastClock makes each sleep of deploy.sh a fifth of a second that counts as
// two seconds.
const fastClock = `    sleep() { command sleep 0.2; SECONDS=$((SECONDS + 2)); }`

// killer is read by bash before deploy.sh (BASH_ENV). It records each command
// of the script, or kills the script and what it started (its process group,
// as a timeout would) just before the command KILL_AT names.
const killer = `case $0 in
*deploy.sh)
    unset BASH_ENV
` + fastClock + `
    set -o functrace
    trap 'if [ "$BASHPID" = "$$" ]; then
        _point="$LINENO ${BASH_COMMAND//$'"'"'\n'"'"'/ }"
        [ -z "${KILL_TRACE:-}" ] || echo "$_point" >>"$KILL_TRACE"
        if [ "$_point" = "${KILL_AT:-}" ]; then kill -KILL -- "-$$"; fi
    fi' DEBUG ;;
esac
`

// points are the places of one run of the script, each once, in order.
func points(t *testing.T, trace string) []string {
	t.Helper()
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(read(t, trace)), "\n") {
		number, command, _ := strings.Cut(line, " ")
		if _, err := strconv.Atoi(number); err != nil || command == "" || seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, line)
	}
	return out
}

// reset puts the server back to a, running, with no trace of another deploy.
func (s *server) reset(other string) {
	s.t.Helper()
	for _, f := range append(s.backups(), filepath.Join(s.home, "releases", commitOf(other))) {
		_ = os.Remove(f)
	}
	ps := s.processes()
	if s.link("klog") == commitOf("a") && s.link("good") == commitOf("a") &&
		len(ps) == 1 && ps[0].binary == commitOf("a") {
		return
	}
	for _, link := range []string{"klog", "good"} {
		path := filepath.Join(s.home, link)
		_ = os.Remove(path)
		if err := os.Symlink("releases/"+commitOf("a"), path); err != nil {
			s.t.Fatal(err)
		}
	}
	s.supervisorctl("restart")
}

func (s *server) supervisorctl(command string) {
	s.t.Helper()
	cmd := exec.Command(filepath.Join(s.bin, "supervisorctl"), command, daemon+":*")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("supervisorctl %s: %v\n%s", command, err, out)
	}
}

// settle waits for a restart that a killed deploy left behind: until
// supervisorctl is not asked anything and one server has stayed the same. No
// server for 5 s is settled too.
func (s *server) settle() {
	s.t.Helper()
	calls := func() []byte { b, _ := os.ReadFile(filepath.Join(s.state, "calls")); return b }
	none := time.Now().Add(5 * time.Second)
	for range 200 {
		before := len(calls())
		pid := s.pid()
		time.Sleep(400 * time.Millisecond)
		if len(calls()) == before && s.pid() == pid && (pid != 0 || time.Now().After(none)) {
			return
		}
	}
	s.t.Fatal("the server did not settle")
}

// left is what a deploy starts from: the links, the files it keeps and the
// binary that is running.
func (s *server) left() string {
	var b strings.Builder
	fmt.Fprintf(&b, "klog=%s good=%s", s.link("klog"), s.link("good"))
	for _, p := range s.processes() {
		fmt.Fprintf(&b, " running=%s", p.binary)
	}
	for _, f := range s.glob("releases/*") {
		if info, err := os.Stat(f); err == nil {
			fmt.Fprintf(&b, " %s:%d", filepath.Base(f), info.Size())
		}
	}
	fmt.Fprintf(&b, " backups=%d new=%d", len(s.backups()), len(s.glob("*.new"))+len(s.glob("backups/.klog-backup-*")))
	return b.String()
}

// killAt kills a deploy of other just before each point in turn. After each,
// the link names a or other and check passes. For each different state that is
// left, a deploy of then succeeds: seen holds the states already tried.
func killAt(t *testing.T, s *server, other, then string, places []string, seen *sync.Map,
	check func(t *testing.T, place string)) {
	env := filepath.Join(s.state, "killer")
	kills, states := 0, 0
	defer func() {
		t.Logf("killed at %d of %d points, and deployed again from %d states", kills, len(places), states)
	}()
	for _, place := range places {
		s.t = t
		s.reset(other)
		cmd := s.command(commitOf(other), "BASH_ENV="+env, "KILL_AT="+place)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		killed := errors.As(err, &exit) && exit.Sys().(syscall.WaitStatus).Signaled()
		if !killed {
			// A point that this run did not reach.
			continue
		}
		kills++
		s.settle()
		if got := s.link("klog"); got != commitOf("a") && got != commitOf(other) {
			t.Fatalf("killed before %q: the klog link names %q\n%s", place, got, out)
		}
		check(t, place)
		if t.Failed() {
			t.Fatalf("killed before %q:\n%s", place, out)
		}
		if _, tried := seen.LoadOrStore(s.left(), true); tried {
			continue
		}
		states++
		out2, ok := s.deploy(then, "BASH_ENV="+env)
		if !ok {
			t.Fatalf("killed before %q: the next deploy failed:\n%s\nthe killed one:\n%s", place, out2, out)
		}
		s.wantRunning(then)
		if t.Failed() {
			t.Fatalf("killed before %q:\n%s", place, out)
		}
	}
}

// inShards gives each of four subtests every fourth place. They run side by
// side, each on a server of its own: a deploy mostly waits.
func inShards(t *testing.T, places []string, shard func(t *testing.T, places []string)) {
	const shards = 4
	for i := range shards {
		var part []string
		for j := i; j < len(places); j += shards {
			part = append(part, places[j])
		}
		t.Run(fmt.Sprintf("shard%d", i), func(t *testing.T) {
			t.Parallel()
			shard(t, part)
		})
	}
}

// killable is a server with a running and the killer to read.
func killable(t *testing.T, names ...string) (*server, string) {
	t.Helper()
	s := running(t, names...)
	env := filepath.Join(s.state, "killer")
	write(t, env, killer, 0o600)
	return s, env
}

func TestDeploy_KilledAtAnyLine(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("many deploys")
	}
	// Long enough between stop and start that a restart killed with the deploy
	// would show.
	slowRestart := func(s *server) { write(t, filepath.Join(s.state, "gap"), "0.7", 0o600) }
	s, env := killable(t, "b")
	slowRestart(s)
	trace := filepath.Join(s.state, "trace")
	s.ok("b", "BASH_ENV="+env, "KILL_TRACE="+trace)
	places := points(t, trace)
	if len(places) < 40 || !slices.ContainsFunc(places, func(p string) bool { return strings.Contains(p, "mv -T") }) {
		t.Fatalf("the trace misses the switch: %q", places)
	}
	// Before it has the lock the script writes nothing a kill could leave.
	from := slices.IndexFunc(places, func(p string) bool { return strings.Contains(p, "exec 9") })
	if from < 0 {
		t.Fatalf("no lock in the trace: %q", places)
	}
	var seen sync.Map
	inShards(t, places[from:], func(t *testing.T, places []string) {
		s, _ := killable(t, "b")
		slowRestart(s)
		killAt(t, s, "b", "b", places, &seen, func(t *testing.T, place string) {
			t.Helper()
			ps := s.processes()
			if len(ps) != 1 || ps[0].binary != commitOf("a") && ps[0].binary != commitOf("b") {
				t.Fatalf("killed before %q: running %v, want the old or the new binary", place, ps)
			}
		})
	})
}

// The same on the way back from a server that is not healthy. There the new
// binary may be what is left, not running: the next deploy repairs that.
func TestDeploy_KilledOnTheWayBack(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("many deploys")
	}
	s, env := killable(t, "b", "dies")
	s.healthWait = 30
	trace := filepath.Join(s.state, "trace")
	out, ok := s.deploy("dies", "BASH_ENV="+env, "KILL_TRACE="+trace)
	if ok {
		t.Fatalf("passed:\n%s", out)
	}
	all := points(t, trace)
	from := slices.IndexFunc(all, func(p string) bool { return strings.Contains(p, "was not healthy within") })
	if from < 0 {
		t.Fatalf("no way back in the trace: %q", all)
	}
	var seen sync.Map
	inShards(t, all[from:], func(t *testing.T, places []string) {
		s, _ := killable(t, "b", "dies")
		s.healthWait = 30
		killAt(t, s, "dies", "b", places, &seen, func(*testing.T, string) {})
	})
}

// --- Helpers -------------------------------------------------------------------

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
