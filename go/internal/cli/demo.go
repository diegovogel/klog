package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/config"
)

// The lines `klog demo reset` prints in place of demo:reset's. PHP's lock is
// its own; klog's holder is usually the server.
const (
	demoResetOutsideDemo = "klog demo reset is only available when KLOG_DEMO=true. Aborting."
	demoResetHeld        = "A klog server or another reset holds the data folder; skipping. " +
		"A running server resets the demo itself: restart it to reset now."
)

// runDemo is `klog demo reset` (architecture 12), in place of demo:reset
// (DemoReset.php). It asks before it wipes a data folder an automatic reset
// leaves alone, unless --force (D138). It refuses before it opens anything
// outside demo mode, and it runs only when no server holds the data folder
// (D136).
func runDemo(ctx context.Context, env *environment, args []string) error {
	if len(args) == 0 || args[0] != "reset" {
		return errUsage
	}
	fs := flag.NewFlagSet("demo reset", flag.ContinueOnError)
	force := fs.Bool("force", false, "do not ask for confirmation")
	if _, err := parseFlags(fs, args[1:], 0); err != nil {
		return err
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	if !app.DemoEnabled(cfg) {
		return printed(demoResetOutsideDemo)
	}
	a, err := app.New(ctx, cfg, app.Options{Migrate: true, Lock: true, Tmp: true, LogOut: env.io.Err})
	if errors.Is(err, config.ErrDataDirInUse) {
		_, err = fmt.Fprintln(env.io.Out, demoResetHeld)
		return err
	}
	if err != nil {
		return err
	}
	// The drain of the error mail is in the close, so it runs on a stopped command too.
	closeApp := func() error { return a.Close(context.WithoutCancel(ctx)) }
	return guarded(ctx, a, env.name, closeApp, func() error {
		if !*force {
			if err := confirmReset(ctx, a, env.io); err != nil {
				return err
			}
		}
		err := a.ResetDemo(ctx, app.ResetOptions{Step: func(line string) { fmt.Fprintln(env.io.Out, line) }})
		if err != nil {
			// PHP's reset dies on an exception, which is mailed.
			return thrown(err.Error())
		}
		_, err = fmt.Fprintln(env.io.Out, "Demo reset complete.")
		return err
	})
}

// confirmReset asks before a reset of what may be a family's data.
func confirmReset(ctx context.Context, a *app.App, stdio IO) error {
	why, err := a.NotTheDemos(ctx)
	if err != nil || why == "" {
		return err
	}
	fmt.Fprintf(stdio.Out, "This may not be the demo's data: %s.\nA reset deletes every memory, account and file in %s.\n",
		why, a.Config.DataDir)
	return confirmed(ctx, stdio)
}
