package cli

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/clippings"
	"github.com/diegovogel/klog/internal/sanitize"
)

// runClippings is `klog clippings fetch-content [--limit=10]`, in place of
// clippings:fetch-content.
func runClippings(ctx context.Context, env *environment, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "fetch-content":
		limit, err := parseFetchLimit(args[1:])
		if err != nil {
			return err
		}
		return env.withApp(ctx, func(a *app.App) error {
			return fetchContent(ctx, a, env.io, limit)
		})
	case "screenshot":
		limit, force, err := parseScreenshotFlags(args[1:])
		if err != nil {
			return err
		}
		return env.withWorkFolder(ctx, func(a *app.App) error {
			return screenshotClippings(ctx, a, env.io, limit, force)
		})
	}
	return errUsage
}

// parseFetchLimit reads fetch-content's flags.
func parseFetchLimit(args []string) (int64, error) {
	return parseLimit(flag.NewFlagSet("clippings fetch-content", flag.ContinueOnError), args)
}

func parseScreenshotFlags(args []string) (limit int64, force bool, err error) {
	fs := flag.NewFlagSet("clippings screenshot", flag.ContinueOnError)
	fs.BoolVar(&force, "force", false, "")
	limit, err = parseLimit(fs, args)
	return limit, force, err
}

// parseLimit parses args with fs's flags and --limit, which reads as PHP does:
// the (int) of its value, so "abc" is 0, and a --limit with no value is 0 too
// (Symfony's optional value). 0 and below mean no limit.
func parseLimit(fs *flag.FlagSet, args []string) (int64, error) {
	args = append([]string(nil), args...)
	for i, a := range args {
		if (a == "--limit" || a == "-limit") && (i+1 == len(args) || strings.HasPrefix(args[i+1], "-")) {
			args[i] = a + "="
		}
	}
	limit := fs.String("limit", "10", "")
	if _, err := parseFlags(fs, args, 0); err != nil {
		return 0, err
	}
	return sanitize.PHPInt(*limit), nil
}

// console writes lines as an artisan command's $this->info and $this->warn.
func console(stdio IO) (say, warn func(format string, args ...any) error) {
	out := &consoleWriter{w: stdio.Out, f: &consoleFormatter{env: stdio.Env}}
	say = func(format string, args ...any) error {
		return out.writeln(fmt.Sprintf(format, args...))
	}
	warn = func(format string, args ...any) error {
		out.f.warned = true
		return say("<warning>"+format+"</warning>", args...)
	}
	return say, warn
}

// fetchContent prints what FetchClippingContent prints. A failed fetch does
// not fail the command.
func fetchContent(ctx context.Context, a *app.App, stdio IO, limit int64) error {
	say, warn := console(stdio)
	f := &clippings.Fetcher{DB: a.Store, Net: a.Net, Now: a.Clock.Now, Log: a.Logger}
	var foundErr error
	res, err := f.Run(ctx, limit, clippings.Progress{
		Found: func(n int) {
			if n == 0 {
				foundErr = say("<info>All web clippings already have content.</info>")
				return
			}
			foundErr = say("<info>Found %d web clipping(s) to fetch.</info>", n)
		},
		Item: func(url string, o clippings.Outcome, err error) error {
			switch o {
			case clippings.Fetched:
				return say("  Fetched: %s", url)
			case clippings.NoContent:
				return warn("  No content: %s", url)
			}
			return warn("  Failed: %s \u2014 %s", url, consoleLiteral(err.Error()))
		},
	})
	if err := cmp.Or(err, foundErr); err != nil || res.Total == 0 {
		return err
	}
	if err := say("<info>Fetched %d/%d clippings. %d failed.</info>", res.Fetched, res.Total, res.Total-res.Fetched); err != nil {
		return err
	}
	if res.Remaining > 0 {
		return say("<info>%d clipping(s) still need content.</info>", res.Remaining)
	}
	return nil
}
