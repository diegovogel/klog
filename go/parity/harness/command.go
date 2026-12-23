package harness

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// allowedCommands are the console commands a test may run against an
// instance, with the Go subcommand each becomes (plan, planned difference
// 5). Anything else is refused: commands that run Composer or npm
// (clippings:install-screenshots, 2fa:install-authenticator and their
// uninstall twins), commands that write into the checkout (key:generate,
// storage:link, config:cache, optimize, view:cache, route:cache), queue
// workers (they would run a queued install job), and commands not reviewed
// yet. Add a command only after reading what it writes.
var allowedCommands = map[string][]string{
	// Writes web_clippings rows; fetches through PublicHttpClient.
	"clippings:fetch-content": {"clippings", "fetch-content"},
	// Writes web_clippings and media rows, and PNG files under storage. Only
	// for clippings it has nothing to do with or whose address is not
	// public: it starts a browser for a public one.
	"clippings:screenshot": {"clippings", "screenshot"},
	// Rebuilds memories_fts in the instance database.
	"search:reindex": {"search", "reindex"},
	// Updates one users row.
	"user:change-role": {"user", "change-role"},
	// Inserts one users row; asks its questions on stdin (CommandInput).
	"user:create": {"user", "create"},
	// Updates one users row and deletes its remembered devices; asks its
	// questions on stdin (CommandInput).
	"user:reset-password": {"user", "reset-password"},
	// Soft-deletes memories in the instance database.
	"memory:delete": {"memories", "delete"},
	// Write storage/framework/down and maintenance.php under the instance's
	// storage folder (LARAVEL_STORAGE_PATH, never the checkout's; index.php
	// requires the checkout's maintenance.php, which these never write), with
	// the file driver phpEnv pins. On Go they write and remove the data
	// folder's "maintenance" marker. Use Instance.Maintenance.
	"down": {"maintenance", "on"},
	"up":   {"maintenance", "off"},
}

// fixedArgs are the only arguments the commands listed here accept. The Go
// app's maintenance mode always answers Retry-After 5 (architecture 8.4), so
// PHP's down is given --retry=5 and the Go subcommand takes none: the PHP
// arguments are not passed on to Go.
var fixedArgs = map[string][]string{
	"down": {"--retry=5"},
	"up":   {},
}

// checkCommand refuses a command outside the allowlist, and options that
// change which files Laravel loads.
func checkCommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("Command: no command given")
	}
	if _, ok := allowedCommands[args[0]]; !ok {
		return fmt.Errorf("Command %q is not in the harness allowlist (see allowedCommands)", args[0])
	}
	if fixed, ok := fixedArgs[args[0]]; ok && !slices.Equal(args[1:], fixed) {
		return fmt.Errorf("Command %s takes exactly %q", args[0], fixed)
	}
	for _, a := range args[1:] {
		// --env=NAME makes Laravel load .env.NAME from the checkout.
		if a == "--env" || strings.HasPrefix(a, "--env=") {
			return fmt.Errorf("Command %s: %s is refused: it picks another dotenv file", args[0], a)
		}
	}
	return nil
}

// Command runs one allowlisted console command against this instance, with
// the server's environment, and returns its output. This is how scheduled
// tasks are tested: the test runs the task instead of waiting for the clock.
func (i *Instance) Command(args ...string) string {
	i.t.Helper()
	return i.command(i.t, args...)
}

func (i *Instance) command(t testing.TB, args ...string) string {
	t.Helper()
	if err := checkCommand(args); err != nil {
		t.Fatal(err)
	}
	var cmd *exec.Cmd
	if i.Target == TargetGo {
		argv := append([]string(nil), allowedCommands[args[0]]...)
		if _, fixed := fixedArgs[args[0]]; !fixed {
			argv = append(argv, args[1:]...)
		}
		cmd = exec.Command(i.tpl.binary, argv...)
		cmd.Dir = i.Root
		cmd.Env = EnvList(i.env)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("klog %s: %v\n%s", strings.Join(argv, " "), err, out)
		}
		return string(out)
	}
	out, err := i.tpl.artisan(i.env, args...)
	if err != nil {
		t.Fatalf("artisan %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// Klog runs the Go binary with this instance's environment, for a command
// that takes folders only the test knows (import-laravel), and returns its
// output and exit status.
func (i *Instance) Klog(args ...string) (string, int) {
	i.t.Helper()
	if i.Target != TargetGo {
		i.t.Fatal("Klog: the instance is not the Go app")
	}
	cmd := exec.Command(i.tpl.binary, args...)
	cmd.Dir = i.Root
	cmd.Env = EnvList(i.env)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		i.t.Fatalf("klog %s: %v", strings.Join(args, " "), err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// PHPScript runs a script of go/parity/testdata with this instance's
// environment, which the interlock has checked, and returns its standard
// output. The script gets the checkout and the instance folder before args,
// and must write inside the instance folder only.
func (i *Instance) PHPScript(name string, args ...string) string {
	i.t.Helper()
	if i.Target != TargetPHP {
		i.t.Fatal("PHPScript: the instance is not the PHP app")
	}
	mod, err := ModuleDir()
	if err != nil {
		i.t.Fatal(err)
	}
	if name != filepath.Base(name) {
		i.t.Fatalf("PHPScript: %q is not a file of parity/testdata", name)
	}
	argv := append(phpArgs(), filepath.Join(mod, "parity", "testdata", name), i.tpl.repo, i.Root)
	cmd := exec.Command(PHPBin(), append(argv, args...)...)
	cmd.Dir = i.tpl.repo
	cmd.Env = EnvList(i.env)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		i.t.Fatalf("%s: %v\n%s%s", name, err, out.String(), errOut.String())
	}
	return out.String()
}

// AppKey is the PHP instances' APP_KEY, which an import of one needs.
func (i *Instance) AppKey() string { return i.tpl.appKey }

// CommandInput runs one allowlisted console command with stdin as the
// answers to its questions, and returns its stdout, its stderr and its exit
// status, so a test can compare a refusal's stream and status too. Artisan runs
// without --no-interaction here: Symfony reads each answer as a line of the
// pipe (a question for a password too, since stty finds no terminal), where
// --no-interaction would answer every question with its default.
func (i *Instance) CommandInput(stdin string, args ...string) (stdout, stderr string, code int) {
	i.t.Helper()
	if err := checkCommand(args); err != nil {
		i.t.Fatal(err)
	}
	if _, fixed := fixedArgs[args[0]]; fixed {
		i.t.Fatalf("CommandInput: %s takes fixed arguments; use Command", args[0])
	}
	var cmd *exec.Cmd
	if i.Target == TargetGo {
		cmd = exec.Command(i.tpl.binary, append(append([]string(nil), allowedCommands[args[0]]...), args[1:]...)...)
		cmd.Dir = i.Root
	} else {
		cmd = exec.Command(PHPBin(), append(append(phpArgs(), "artisan"), args...)...)
		cmd.Dir = i.tpl.repo
	}
	cmd.Env = EnvList(i.env)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), errOut.String(), 0
	case errors.As(err, &exit):
		return out.String(), errOut.String(), exit.ExitCode()
	}
	i.t.Fatalf("%s: %v\n%s%s", strings.Join(args, " "), err, out.String(), errOut.String())
	return "", "", -1
}
