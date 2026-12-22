// Package cli is the klog command line (architecture 12): one flag.FlagSet
// per subcommand, the global --env-file flag before the subcommand, and exit
// codes 0 (ok), 1 (failure) and 2 (usage).
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/config"
)

// IO is what a command reads and writes. Env is the process environment
// (os.Environ), passed in so tests choose it.
type IO struct {
	In         io.Reader
	Out, Err   io.Writer
	IsTerminal func() bool
	Env        []string
}

// StdIO is the process's own streams and environment. IsTerminal is the
// terminal get-ioctl on stdin (architecture 12): /dev/null, a pipe or a file
// is not one.
func StdIO() IO {
	return IO{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, IsTerminal: func() bool { return isTerminal(os.Stdin.Fd()) }, Env: os.Environ()}
}

// Version is set at build time with -ldflags "-X github.com/diegovogel/klog/internal/cli.Version=...".
var Version = "dev"

const usageText = `usage: klog [--env-file=PATH] COMMAND
commands:
  serve                                  run the server
  version                                print versions
  config check                           print the effective configuration, secrets redacted
  backup [--media] DEST                  write a consistent copy of the database (--media: and its files) to DEST
  maintenance on|off                     turn maintenance mode on or off
  import-laravel --from=DIR --to=DIR     import a stopped Laravel Klog into a new data folder
  user create                            create a user (asks for name, email, password and role)
  user reset-password                    set a user's password and sign out every device
  user change-role EMAIL admin|member    change a user's role
  memories delete [--before=DATE] [--force] [-n]  delete memories (and their media and clippings)
  search reindex                         rebuild the search index
  seed [--force]                         add test data, with an administrator whose password is published
  demo reset                             wipe and re-seed the demo (KLOG_DEMO=true, server stopped)
  clippings fetch-content [--limit=10]   fetch text for web clippings (0: no limit)
  clippings screenshot [--limit=10] [--force]  screenshot web clippings (--force: replace screenshots)
  screenshots check                      check that Chromium can take screenshots`

// errUsage is a usage error: exit 2 with the usage text.
var errUsage = errors.New("usage")

type command struct {
	name string
	run  func(ctx context.Context, env *environment, args []string) error
}

var commands = []command{
	{"serve", runServe},
	{"version", runVersion},
	{"config", runConfig},
	{"backup", runBackup},
	{"maintenance", runMaintenance},
	{"import-laravel", runImport},
	{"user", runUser},
	{"memories", runMemories},
	{"search", runSearch},
	{"seed", runSeed},
	{"demo", runDemo},
	{"clippings", runClippings},
	{"screenshots", runScreenshots},
}

// environment is what every command gets: the streams, its name, and the
// configuration loaded on first use.
type environment struct {
	io      IO
	name    string
	envFile string
}

func (e *environment) config() (*config.Config, error) {
	cfg, err := config.Load(e.io.Env, e.envFile)
	if err != nil {
		return nil, fmt.Errorf("configuration:\n  %s", strings.ReplaceAll(err.Error(), "\n", "\n  "))
	}
	return cfg, nil
}

// withApp runs fn on an app opened as artisan opens it: without the data
// folder's lock and without migrating, so a command runs beside a live
// server. It closes without the checkpoint (app.CloseRunning), after any
// error mail is sent.
func (e *environment) withApp(ctx context.Context, fn func(a *app.App) error) error {
	cfg, err := e.config()
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{LogOut: e.io.Err})
	if err != nil {
		return err
	}
	err = guard(ctx, a, e.name, func() error { return fn(a) })
	if closeErr := a.CloseRunning(); err == nil {
		err = closeErr
	}
	return err
}

// Main runs one command and returns its exit code.
func Main(ctx context.Context, args []string, stdio IO) int {
	global := flag.NewFlagSet("klog", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	envFile := global.String("env-file", "", "read settings from this file (the environment wins)")
	if err := global.Parse(args); err != nil || global.NArg() == 0 {
		fmt.Fprintln(stdio.Err, usageText)
		return 2
	}
	name, rest := global.Arg(0), global.Args()[1:]
	env := &environment{io: stdio, name: name, envFile: *envFile}
	for _, c := range commands {
		if c.name != name {
			continue
		}
		return exitCode(stdio, name, c.run(ctx, env, rest))
	}
	fmt.Fprintln(stdio.Err, usageText)
	return 2
}

// exitCode reports a command's error and returns its exit code. A printed
// error (a PHP command's own refusal) or a thrown one (what PHP ends with an
// exception) goes as it is to stdio.Out, where artisan prints both;
// anything else to stdio.Err after the command name.
func exitCode(stdio IO, name string, err error) int {
	var shown printed
	var exception thrown
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintln(stdio.Err, usageText)
		return 2
	case errors.As(err, &shown):
		fmt.Fprintln(stdio.Out, shown)
		return 1
	case errors.As(err, &exception):
		fmt.Fprintln(stdio.Out, exception)
		return 1
	default:
		fmt.Fprintf(stdio.Err, "klog %s: %v\n", name, err)
		return 1
	}
}

// parseFlags parses a subcommand's flags; any error or leftover argument
// beyond want is a usage error.
func parseFlags(fs *flag.FlagSet, args []string, want int) ([]string, error) {
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil || fs.NArg() != want {
		return nil, errUsage
	}
	return fs.Args(), nil
}
