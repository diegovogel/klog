package harness

import (
	"fmt"
	"os/exec"
	"strings"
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
	// Rebuilds memories_fts in the instance database.
	"search:reindex": {"search", "reindex"},
	// Updates one users row.
	"user:change-role": {"user", "change-role"},
	// Soft-deletes memories in the instance database.
	"memory:delete": {"memories", "delete"},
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
	if err := checkCommand(args); err != nil {
		i.t.Fatal(err)
	}
	var cmd *exec.Cmd
	if i.Target == TargetGo {
		argv := append(append([]string(nil), allowedCommands[args[0]]...), args[1:]...)
		cmd = exec.Command(i.tpl.binary, argv...)
		cmd.Dir = i.Root
		cmd.Env = EnvList(i.env)
		out, err := cmd.CombinedOutput()
		if err != nil {
			i.t.Fatalf("klog %s: %v\n%s", strings.Join(argv, " "), err, out)
		}
		return string(out)
	}
	out, err := i.tpl.artisan(i.env, args...)
	if err != nil {
		i.t.Fatalf("artisan %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}
