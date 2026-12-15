package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

var listeningRE = regexp.MustCompile(`^listening on (http://127\.0\.0\.1:[1-9][0-9]*)$`)

func TestRun_Version(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"version"}, &out, &errOut, os.Getenv); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, errOut.String())
	}
	if got := out.String(); got != "klog dev\n" {
		t.Errorf("version printed %q", got)
	}
}

func TestRun_UsageOnUnknownOrMissingCommand(t *testing.T) {
	for _, args := range [][]string{nil, {"migrate"}} {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), args, &out, &errOut, os.Getenv); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
		if !strings.Contains(errOut.String(), "usage:") {
			t.Errorf("%v: stderr %q has no usage line", args, errOut.String())
		}
	}
}

func TestServe_ReportsBoundPortAndAnswers404(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pr, pw := io.Pipe()
	env := map[string]string{"KLOG_LISTEN": "127.0.0.1:0"}
	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, []string{"serve"}, pw, io.Discard, func(k string) string { return env[k] })
		pw.Close()
	}()

	line, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatalf("reading the listening line: %v", err)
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
			t.Errorf("serve exited %d after cancel", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not stop after its context was cancelled")
	}
}

func TestServe_BindFailureIsAnError(t *testing.T) {
	var errOut bytes.Buffer
	env := map[string]string{"KLOG_LISTEN": "127.0.0.1:not-a-port"}
	code := run(context.Background(), []string{"serve"}, io.Discard, &errOut, func(k string) string { return env[k] })
	if code != 1 || !strings.Contains(errOut.String(), "klog serve:") {
		t.Errorf("exit %d, stderr %q", code, errOut.String())
	}
}

// TestHelperMain is not a test: TestMain_ExitsOnSignal runs the real main in
// a child process through it.
func TestHelperMain(t *testing.T) {
	if os.Getenv("KLOG_TEST_RUN_MAIN") != "1" {
		t.Skip("helper for TestMain_ExitsOnSignal")
	}
	os.Args = []string{"klog", "serve"}
	main()
}

func TestMain_ExitsOnSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		t.Run(sig.String(), func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMain$")
			cmd.Env = append(os.Environ(), "KLOG_TEST_RUN_MAIN=1", "KLOG_LISTEN=127.0.0.1:0")
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			line, err := bufio.NewReader(stdout).ReadString('\n')
			if err != nil || !listeningRE.MatchString(strings.TrimSuffix(line, "\n")) {
				t.Fatalf("readiness line %q, %v", line, err)
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("exit after %v: %v", sig, err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("still running 10s after %v", sig)
			}
		})
	}
}
