package cli

import (
	"context"
	"errors"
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
// (DemoReset.php). Somebody typed it, so it wipes whatever database demo
// mode is given. It refuses before it opens anything outside demo mode, and
// it runs only when no server holds the data folder (D136).
func runDemo(ctx context.Context, env *environment, args []string) error {
	if len(args) != 1 || args[0] != "reset" {
		return errUsage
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
	err = guard(ctx, a, env.name, func() error {
		err := a.ResetDemo(ctx, app.ResetOptions{Step: func(line string) { fmt.Fprintln(env.io.Out, line) }})
		if err != nil {
			// PHP's reset dies on an exception, which is mailed.
			return thrown(err.Error())
		}
		_, err = fmt.Fprintln(env.io.Out, "Demo reset complete.")
		return err
	})
	// The drain of the error mail is here, so it runs on a stopped command too.
	if closeErr := a.Close(context.WithoutCancel(ctx)); err == nil {
		err = closeErr
	}
	return err
}
