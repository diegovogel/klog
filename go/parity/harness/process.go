package harness

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"syscall"
	"time"
)

// watchdogScript starts the server and, beside it, a reader on a pipe whose
// other end the test process holds. When that pipe closes (cleanup, or the
// test binary dying from a panic, a timeout or kill -9) the reader kills the
// whole process group. The shell waits for the server, so an early exit is
// seen at once. Descriptor 3 is needed because a background command's stdin
// is /dev/null in a non-interactive shell. Plain POSIX sh: CI's /bin/sh is
// dash, and TestWatchdog runs it under both.
const watchdogScript = `exec 3<&0; "$@" & pid=$!; (cat <&3 >/dev/null; kill -9 0) & wait "$pid"`

// readyREs match the line a server prints once it holds its port. Readiness
// is that line from this process's own output, never an HTTP probe: with
// many servers starting at once a probe can reach another test's server.
var (
	phpReadyRE = regexp.MustCompile(`Development Server \(http://127\.0\.0\.1:(\d+)\) started`)
	goReadyRE  = regexp.MustCompile(`^listening on http://127\.0\.0\.1:(\d+)$`)
)

// readyTimeout bounds a server's start. PHP's first start on a cold CI runner
// is the slow case.
const readyTimeout = 30 * time.Second

type processSpec struct {
	shell   string // "/bin/sh" unless a test runs the watchdog under another shell
	argv    []string
	dir     string
	env     []string
	logPath string
	readyRE *regexp.Regexp
}

// process is one server under its watchdog.
type process struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	exited  chan struct{} // closed when the watchdog shell (and so the server) has exited
	drained chan struct{} // closed when every writer of the output pipe is gone
	port    int
}

// startProcess starts the server and waits until its own output reports the
// port it bound. A server that exits before or right after that is an error.
func startProcess(spec processSpec) (*process, error) {
	if spec.shell == "" {
		spec.shell = "/bin/sh"
	}
	logFile, err := os.Create(spec.logPath)
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		logFile.Close()
		return nil, err
	}
	cmd := exec.Command(spec.shell, append([]string{"-c", watchdogScript, "sh"}, spec.argv...)...)
	cmd.Dir = spec.dir
	cmd.Env = spec.env
	cmd.Stdout = w
	cmd.Stderr = w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		r.Close()
		w.Close()
		logFile.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		logFile.Close()
		return nil, err
	}
	w.Close() // the children hold the only write ends now

	p := &process{cmd: cmd, stdin: stdin, exited: make(chan struct{}), drained: make(chan struct{})}
	go func() { cmd.Wait(); close(p.exited) }()

	ready := make(chan int, 1)
	go func() {
		defer close(p.drained)
		defer logFile.Close()
		defer r.Close()
		br := bufio.NewReader(r)
		found := false
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				logFile.WriteString(line)
				if !found {
					if m := spec.readyRE.FindStringSubmatch(trimEOL(line)); m != nil {
						if port, perr := strconv.Atoi(m[1]); perr == nil && port > 0 {
							found = true
							ready <- port
						}
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case p.port = <-ready:
	case <-p.exited:
		p.stop()
		return nil, errors.New("server exited before reporting its port")
	case <-time.After(readyTimeout):
		p.stop()
		return nil, fmt.Errorf("server did not report its port within %s", readyTimeout)
	}
	if p.hasExited() {
		p.stop()
		return nil, errors.New("server exited right after reporting its port")
	}
	return p, nil
}

func trimEOL(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

func (p *process) hasExited() bool {
	select {
	case <-p.exited:
		return true
	default:
		return false
	}
}

// refusing reports whether nothing listens on the server's port any more.
// A process's listening socket closes the moment it dies, before anything
// reaps it, so this sees a server that died an instant ago, which the
// watchdog shell may not have noticed yet. Only a refused connection
// counts: a slow server is alive.
func (p *process) refusing() bool {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(p.port), time.Second)
	if err != nil {
		return errors.Is(err, syscall.ECONNREFUSED)
	}
	conn.Close()
	return false
}

// diedOnItsOwn waits for the watchdog shell and reports whether the server
// ended without the harness stopping it. The shell ends normally only when
// its `wait` returned, that is when the server exited (or was killed by
// someone else); when the harness stops the server, the group kill takes
// the shell with it, so it ends by SIGKILL.
func (p *process) diedOnItsOwn() bool {
	<-p.exited
	ws, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	return !ok || !(ws.Signaled() && ws.Signal() == syscall.SIGKILL)
}

// stop kills the process group and waits for it and its output to end.
func (p *process) stop() {
	// The shell goes first, so it ends by SIGKILL and never sees the server
	// go, which would read as a death on its own (diedOnItsOwn).
	p.cmd.Process.Signal(syscall.SIGKILL)
	p.stdin.Close() // the watchdog kills the group, and so do we:
	killGroup(p.cmd.Process.Pid)
	<-p.exited
	select {
	case <-p.drained:
	case <-time.After(5 * time.Second):
	}
}

// killGroup sends SIGKILL to the group until it is empty. One signal is not
// enough: a child forked while the signal is delivered can miss it (seen on
// macOS), and would keep the output pipe open.
func killGroup(pgid int) {
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(-pgid, syscall.SIGKILL) == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}
