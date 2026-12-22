package main

import (
	"bufio"
	"encoding/base64"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

var listeningRE = regexp.MustCompile(`^listening on (http://127\.0\.0\.1:[1-9][0-9]*)$`)

// TestHelperMain is not a test: TestMain_ExitsOnSignal runs the real main in
// a child process through it. The switch is not a KLOG_ name, which the
// configuration would refuse as unknown.
func TestHelperMain(t *testing.T) {
	if os.Getenv("KLOGTEST_RUN_MAIN") != "1" {
		t.Skip("helper for TestMain_ExitsOnSignal")
	}
	os.Args = []string{"klog", "serve"}
	main()
}

func TestMain_ExitsOnSignal(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			if signal.Ignored(sig) {
				t.Skip("this process ignores it, and so would klog")
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperMain$")
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"KLOGTEST_RUN_MAIN=1",
				"KLOG_LISTEN=127.0.0.1:0",
				"KLOG_URL=http://127.0.0.1",
				"KLOG_DATA_DIR=" + t.TempDir(),
				"KLOG_SECRET=" + base64.StdEncoding.EncodeToString([]byte("main-test-secret-of-32-bytes-ok!")),
				"KLOG_MAIL_TRANSPORT=log",
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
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
