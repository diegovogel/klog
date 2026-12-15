package harness

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The two apps a parity run can judge.
const (
	TargetPHP = "php"
	TargetGo  = "go"
)

// modulePath identifies the Go module whose root holds parity/GO_PHASE.
const modulePath = "github.com/diegovogel/klog"

// The flags live in this package, not in a test file, so every test binary
// that imports the harness accepts them: `go test ./parity/... -target=go`
// then works for the harness's own tests as well as the parity suite.
var (
	targetFlag = flag.String("target", TargetPHP,
		`app under test: "php" (the Laravel checkout, under php -S) or "go" (the binary built from cmd/klog)`)
	forceFlag = flag.Bool("force", false,
		"on -target=go, run tests whose phase is above GO_PHASE instead of skipping them")
)

// Target is the app under test, from -target.
func Target() (string, error) {
	switch *targetFlag {
	case TargetPHP, TargetGo:
		return *targetFlag, nil
	}
	return "", fmt.Errorf("-target=%q: want %q or %q", *targetFlag, TargetPHP, TargetGo)
}

// ModuleDir is the root of the Go module (the folder holding go.mod), found
// by walking up from the working directory, which `go test` sets to the
// package folder.
func ModuleDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if isModuleRoot(filepath.Join(dir, "go.mod")) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod for module %s above the working directory", modulePath)
		}
		dir = parent
	}
}

func isModuleRoot(goMod string) bool {
	f, err := os.Open(goMod)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fields := strings.Fields(sc.Text()); len(fields) == 2 && fields[0] == "module" {
			return fields[1] == modulePath
		}
	}
	return false
}

// RepoDir is the Laravel checkout: KLOG_PHP_REPO, or by default the
// repository that contains the Go module. The harness only ever reads it.
func RepoDir() (string, error) {
	if v := os.Getenv("KLOG_PHP_REPO"); v != "" {
		return filepath.Abs(v)
	}
	mod, err := ModuleDir()
	if err != nil {
		return "", err
	}
	return filepath.Dir(mod), nil
}

// PHPBin is the PHP CLI: KLOG_PHP_BIN, or "php" from PATH.
func PHPBin() string {
	if v := os.Getenv("KLOG_PHP_BIN"); v != "" {
		return v
	}
	return "php"
}

// GoPhase reads parity/GO_PHASE: the last plan phase whose parity tests the
// Go app must pass. Each phase PR raises it.
func GoPhase() (int, error) {
	mod, err := ModuleDir()
	if err != nil {
		return 0, err
	}
	return ReadGoPhase(filepath.Join(mod, "parity", "GO_PHASE"))
}

// ReadGoPhase parses a GO_PHASE file: one integer, surrounding space ignored.
func ReadGoPhase(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s: want one non-negative integer, got %q", path, b)
	}
	return n, nil
}

// FirstPhase and LastPhase bound the plan phases a parity test can name:
// phase 2 built the harness, phase 10 is the last that ports code.
const (
	FirstPhase = 2
	LastPhase  = 10
)

var declared sync.Map // test name -> phase

// GoFrom declares the plan phase from which the Go app must pass this test.
// Every test that starts an instance must call it first (New refuses
// otherwise), so CI can run the whole suite against Go at any phase: on
// -target=go a test above GO_PHASE is skipped unless -force is set. On
// -target=php every test runs, because a parity test only counts once it
// passes against PHP.
func GoFrom(t testing.TB, phase int) {
	t.Helper()
	// A phase past the last would skip the test on Go for good, unseen.
	if phase < FirstPhase || phase > LastPhase {
		t.Fatalf("GoFrom(%d): parity phases are %d to %d", phase, FirstPhase, LastPhase)
	}
	declared.Store(t.Name(), phase)
	// Names repeat under -count=N: forget this run's phase when it ends.
	name := t.Name()
	t.Cleanup(func() { declared.Delete(name) })
	target, err := Target()
	if err != nil {
		t.Fatal(err)
	}
	if target != TargetGo || *forceFlag {
		return
	}
	current, err := GoPhase()
	if err != nil {
		t.Fatal(err)
	}
	if phase > current {
		t.Skipf("Go is expected to pass this from phase %d; GO_PHASE is %d (-force runs it anyway)", phase, current)
	}
}

// declaredPhase finds the phase declared by t or by one of its parents.
func declaredPhase(t testing.TB) (int, error) {
	name := t.Name()
	for {
		if v, ok := declared.Load(name); ok {
			return v.(int), nil
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			return 0, errors.New("call harness.GoFrom(t, phase) before harness.New")
		}
		name = name[:i]
	}
}
