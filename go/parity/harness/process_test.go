package harness

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// shells are the /bin/sh flavours the watchdog must work under: macOS's
// bash-based sh and Linux CI's dash. Each binary is listed once: on Linux
// /bin/sh, /bin/dash and /usr/bin/dash are usually all the same dash.
func shells(t *testing.T) []string {
	var out []string
	seen := map[string]bool{}
	for _, sh := range []string{"/bin/sh", "/bin/dash", "/usr/bin/dash"} {
		real, err := filepath.EvalSymlinks(sh)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		out = append(out, sh)
	}
	if len(out) == 0 {
		t.Fatal("no POSIX shell found")
	}
	return out
}

// testSpec is a processSpec for a fake server under shell sh ("" for
// /bin/sh), with its own folder and log.
func testSpec(t *testing.T, sh string, argv []string) processSpec {
	return processSpec{shell: sh, argv: argv, dir: t.TempDir(), env: []string{"PATH=" + os.Getenv("PATH")},
		logPath: filepath.Join(t.TempDir(), "log"), readyRE: goReadyRE}
}

func groupGone(pgid int, within time.Duration) bool {
	return WaitFor(within, func() bool { return syscall.Kill(-pgid, 0) == syscall.ESRCH })
}

// A fake server: starts a child process, then prints a readiness line for a
// port it does not hold, so the test can see the whole group die.
func fakeServer(port int) []string {
	return []string{"/bin/sh", "-c", fmt.Sprintf(`sleep 600 & echo "listening on http://127.0.0.1:%d"; wait`, port)}
}

func TestWatchdog_KillsTheGroupWhenThePipeCloses(t *testing.T) {
	for _, sh := range shells(t) {
		t.Run(sh, func(t *testing.T) {
			p, err := startProcess(testSpec(t, sh, fakeServer(4242)))
			if err != nil {
				t.Fatal(err)
			}
			if p.port != 4242 {
				t.Errorf("port %d", p.port)
			}
			pgid := p.cmd.Process.Pid
			p.stdin.Close() // what the death of the test binary does
			if !groupGone(pgid, 5*time.Second) {
				killGroup(pgid)
				t.Fatalf("process group %d survived the closed pipe under %s", pgid, sh)
			}
			<-p.exited
		})
	}
}

func TestStartProcess_EarlyExitIsAnError(t *testing.T) {
	for _, sh := range shells(t) {
		_, err := startProcess(testSpec(t, sh, []string{"/bin/sh", "-c", "echo starting; exit 3"}))
		if err == nil || !strings.Contains(err.Error(), "exited before reporting its port") {
			t.Errorf("%s: got %v", sh, err)
		}
	}
}

// A line that mentions another port, or arrives on another process's
// output, is not readiness: only this process's own line counts.
func TestStartProcess_ReadinessIsTheProcesssOwnLine(t *testing.T) {
	argv := []string{"/bin/sh", "-c", `sleep 600 & echo "proxy for listening on http://127.0.0.1:1111 elsewhere"; echo "listening on http://127.0.0.1:2222"; wait`}
	p, err := startProcess(testSpec(t, "", argv))
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop()
	if p.port != 2222 {
		t.Errorf("port %d, want 2222", p.port)
	}
	// php -S prints its line on its own output too.
	if m := phpReadyRE.FindStringSubmatch("[Tue Dec 15 08:47:00 2026] PHP 8.4.28 Development Server (http://127.0.0.1:61490) started"); m == nil || m[1] != "61490" {
		t.Errorf("php readiness line not recognised: %v", m)
	}
}

// Two instances started together each talk to their own server: the base
// URL is the port the process itself reported, and each server logs only
// its own requests.
func TestInstance_EachTestTalksToItsOwnServer(t *testing.T) {
	GoFrom(t, 2)
	a := New(t, Options{})
	b := New(t, Options{})
	if a.BaseURL == b.BaseURL {
		t.Fatalf("both instances at %s", a.BaseURL)
	}
	for _, inst := range []*Instance{a, b} {
		port := strings.TrimPrefix(inst.BaseURL, "http://127.0.0.1:")
		if !strings.Contains(inst.ServerLog(), "127.0.0.1:"+port) {
			t.Errorf("%s: server log does not report port %s:\n%s", inst.BaseURL, port, inst.ServerLog())
		}
		c := inst.NewClient(t)
		r := c.Get("/robots.txt?from=" + port)
		if r.Status != http.StatusOK {
			t.Errorf("%s: /robots.txt answered %d", inst.BaseURL, r.Status)
		}
	}
	if inst := a; inst.Target == TargetPHP {
		pa := strings.TrimPrefix(a.BaseURL, "http://127.0.0.1:")
		pb := strings.TrimPrefix(b.BaseURL, "http://127.0.0.1:")
		// php -S answers before its log line is in the file.
		for deadline := time.Now().Add(5 * time.Second); !strings.Contains(a.ServerLog(), "from="+pa) && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		if !strings.Contains(a.ServerLog(), "from="+pa) || strings.Contains(a.ServerLog(), "from="+pb) {
			t.Errorf("server log of %s:\n%s", a.BaseURL, a.ServerLog())
		}
	}
}

// A server that exits fails the test at the next request, even though the
// harness could still have read an answer.
func TestInstance_ExitedServerFailsTheTest(t *testing.T) {
	GoFrom(t, 2)
	inst := New(t, Options{ErrorsExpected: true})
	killGroup(inst.proc.cmd.Process.Pid)
	<-inst.proc.exited
	rec := &fakeTB{TB: t}
	rec.capture(func() { inst.checkAlive(rec) })
	if !strings.Contains(rec.fatal, "server has exited") {
		t.Errorf("checkAlive after exit recorded %q", rec.fatal)
	}
}

// fakeTB records what the harness reports instead of failing the test.
// Fatal stops the call, as testing.T does, with a panic that capture
// recovers.
type fakeTB struct {
	testing.TB
	errors []string
	fatal  string
}

type fakeFatal struct{}

func (r *fakeTB) Helper()             {}
func (r *fakeTB) Failed() bool        { return len(r.errors) > 0 || r.fatal != "" }
func (r *fakeTB) Skipped() bool       { return false }
func (r *fakeTB) Logf(string, ...any) {}
func (r *fakeTB) Errorf(format string, a ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, a...))
}
func (r *fakeTB) Fatal(args ...any) {
	r.fatal = fmt.Sprint(args...)
	panic(fakeFatal{})
}
func (r *fakeTB) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
	panic(fakeFatal{})
}

// capture runs f and recovers a fakeTB Fatal; any other panic goes on.
func (r *fakeTB) capture(f func()) {
	defer func() {
		if v := recover(); v != nil {
			if _, ok := v.(fakeFatal); !ok {
				panic(v)
			}
		}
	}()
	f()
}

// A server that ends after the test's last response, on its own or killed
// by someone other than the harness, fails the test at Close. One the
// harness stops does not. The fake servers report a port the test holds
// open, except where the port going away is the sign of death.
func TestInstance_CloseReportsAServerThatDied(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Cleanup, not defer: the parallel subtests run after this function returns.
	t.Cleanup(func() { ln.Close() })
	live := ln.Addr().(*net.TCPAddr).Port
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := closed.Addr().(*net.TCPAddr).Port
	closed.Close()

	for _, sh := range shells(t) {
		for name, c := range map[string]struct {
			script string
			port   int
			wait   bool // for the server to end before Close
			died   bool
		}{
			"exits 0":       {`echo "listening on http://127.0.0.1:%d"; sleep 0.2; exit 0`, live, true, true},
			"killed by -9":  {`echo "listening on http://127.0.0.1:%d"; sleep 0.2; kill -9 $$`, live, true, true},
			"still running": {`sleep 600 & echo "listening on http://127.0.0.1:%d"; wait`, live, false, false},
			// What Close sees in the instant after a death, before the
			// watchdog shell has noticed: the port no longer answers.
			"port gone": {`sleep 600 & echo "listening on http://127.0.0.1:%d"; wait`, gone, false, true},
		} {
			t.Run(sh+"/"+name, func(t *testing.T) {
				t.Parallel()
				p, err := startProcess(testSpec(t, sh, []string{"/bin/sh", "-c", fmt.Sprintf(c.script, c.port)}))
				if err != nil {
					t.Fatal(err)
				}
				if c.wait {
					<-p.exited
				}
				rec := &fakeTB{TB: t}
				inst := &Instance{Target: TargetGo, Root: t.TempDir(), t: rec, proc: p, opts: Options{ErrorsExpected: true}}
				inst.Close()
				reported := strings.Contains(strings.Join(rec.errors, "\n"), "server exited during the test")
				if reported != c.died {
					t.Errorf("reported %v, want %v (errors %q)", reported, c.died, rec.errors)
				}
			})
		}
	}
}

func TestInstance_RequiresGoFromAndMain(t *testing.T) {
	rec := &fakeTB{TB: t}
	rec.capture(func() { New(rec, Options{}) })
	if !strings.Contains(rec.fatal, "GoFrom") {
		t.Errorf("New without GoFrom: %q", rec.fatal)
	}
}

// TestHelperHang is not a test. TestWatchdog_KilledTestBinary runs it in a
// child process: it starts servers, prints where they are, then blocks
// until it is killed.
func TestHelperHang(t *testing.T) {
	if os.Getenv("KLOG_PARITY_HANG") == "" {
		t.Skip("helper for TestWatchdog_KilledTestBinary")
	}
	GoFrom(t, 2)
	for range 2 {
		app := New(t, Options{})
		fmt.Printf("SERVER %d %s %s\n", app.proc.cmd.Process.Pid, app.BaseURL, app.tpl.dir)
	}
	fmt.Println("READY")
	select {}
}

// A test binary that dies without running cleanups (kill -9, a panic, the
// go test timeout) leaves no server and no template folder behind.
func TestWatchdog_KilledTestBinary(t *testing.T) {
	GoFrom(t, 2)
	target, _ := Target()
	child := exec.Command(os.Args[0], "-test.run=^TestHelperHang$", "-target="+target)
	child.Env = append(os.Environ(), "KLOG_PARITY_HANG=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Process.Kill()

	type server struct {
		pgid      int
		url, tplD string
	}
	var servers []server
	lines := bufio.NewScanner(out)
	serverRE := regexp.MustCompile(`^SERVER (\d+) (\S+) (\S+)$`)
	for lines.Scan() {
		if m := serverRE.FindStringSubmatch(lines.Text()); m != nil {
			pgid, _ := strconv.Atoi(m[1])
			servers = append(servers, server{pgid, m[2], m[3]})
		}
		if lines.Text() == "READY" {
			break
		}
	}
	go io.Copy(io.Discard, out)
	if len(servers) != 2 {
		t.Fatalf("child reported %d servers", len(servers))
	}
	for _, s := range servers {
		resp, err := http.Get(s.url + "/robots.txt")
		if err != nil {
			t.Fatalf("%s not serving before the kill: %v", s.url, err)
		}
		resp.Body.Close()
	}

	child.Process.Signal(syscall.SIGKILL) // no cleanup runs in the child
	child.Wait()

	for _, s := range servers {
		if !groupGone(s.pgid, 5*time.Second) {
			killGroup(s.pgid)
			t.Fatalf("process group %d survived its test binary", s.pgid)
		}
		if resp, err := http.Get(s.url + "/robots.txt"); err == nil {
			resp.Body.Close()
			t.Errorf("%s still answers after the kill", s.url)
		}
	}
	tplDir := servers[0].tplD
	gone := WaitFor(10*time.Second, func() bool {
		_, err := os.Stat(tplDir)
		return os.IsNotExist(err)
	})
	if !gone {
		os.RemoveAll(tplDir)
		t.Fatalf("template folder %s survived its test binary", tplDir)
	}
}
