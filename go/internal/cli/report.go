package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/mail"
)

// What artisan reports, and so mails, klog logs at error while the app is
// still open.

// thrown is what PHP ends with an exception that shows a defect or a broken
// setup: printed as printed is, and mailed. Like artisan's, its output has
// nothing but that line.
type thrown string

func (t thrown) Error() string { return string(t) }

// reportable reports whether err is one artisan would report: not a
// refusal, a usage error or the end of a stopped command.
func reportable(ctx context.Context, err error) bool {
	var refusal printed
	return err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) &&
		!errors.Is(err, errUsage) && !errors.As(err, &refusal)
}

// guard runs a command's work on a and logs the failure, or the panic, that
// artisan would report. A panic comes back as an error.
func guard(ctx context.Context, a *app.App, command string, fn func() error) (err error) {
	log := context.WithoutCancel(ctx)
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("panic: %v", v)
			a.Logger.LogAttrs(log, slog.LevelError, err.Error(),
				slog.String("command", command), slog.String("stack", string(debug.Stack())))
		}
	}()
	if err = fn(); reportable(ctx, err) {
		var shown thrown
		if errors.As(err, &shown) {
			log = mail.MailOnly(log)
		}
		a.Logger.LogAttrs(log, slog.LevelError, err.Error(), slog.String("command", command), slog.Any("err", err))
	}
	return err
}

// guarded runs fn under guard, then closes a, and keeps the first error.
func guarded(ctx context.Context, a *app.App, command string, closeApp, fn func() error) error {
	err := guard(ctx, a, command, fn)
	if closeErr := closeApp(); err == nil {
		err = closeErr
	}
	return err
}
