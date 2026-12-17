package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/importer"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/web"
	"github.com/diegovogel/klog/internal/web/assets"
	"github.com/diegovogel/klog/internal/web/public"
	"github.com/diegovogel/klog/internal/web/templates"
)

// runServe takes the data folder's lock, takes its own work folder
// tmp/<pid>/, opens and migrates the database, binds the listener, and
// hands the web app to app.Serve, which sweeps, settles the jobs a dead
// server left, starts the worker and then HTTP, and owns the shutdown
// order (architecture 8.3). The lock comes first, so a second server on
// the same folder (an overlapping restart) refuses before it migrates or
// sweeps anything, and it is released last. The address is printed once
// HTTP accepts, so a caller that asked for port 0 learns the port this
// process holds (the harness's readiness protocol), and serve logs nothing
// at start but the media conversion report (app.StartMedia) and then the
// request records, since the harness fails on any other output.
func runServe(ctx context.Context, env *environment, args []string) error {
	if _, err := parseFlags(flag.NewFlagSet("serve", flag.ContinueOnError), args, 0); err != nil {
		return err
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{Migrate: true, Lock: true, Tmp: true, LogOut: env.io.Err})
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings {
		a.Logger.Warn(w)
	}
	srv, err := newWebServer(a)
	if err != nil {
		_ = a.Close(context.Background())
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		_ = a.Close(context.Background())
		return err
	}
	// After the listener, so a taken port fails before the programs run;
	// before Serve, whose recovery runs the job's failure hook.
	if _, err := a.StartMedia(ctx, app.MediaOptions{SearchPath: envValue(env.io.Env, "PATH")}); err != nil {
		_ = ln.Close()
		_ = a.Close(context.Background())
		return err
	}
	if beforeServe != nil {
		beforeServe(a)
	}
	return a.Serve(ctx, app.ServeOptions{
		Listener: ln,
		Handler:  srv,
		Ready:    func() { fmt.Fprintf(env.io.Out, "listening on http://%s\n", ln.Addr()) },
		Grace:    shutdownGrace,
		Cut:      shutdownCut,
	})
}

// envValue is the value of name in a process environment, "" when unset.
func envValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], name+"="); ok {
			return v
		}
	}
	return ""
}

// beforeServe, when set, gets the app just before Serve (tests: job
// handlers, queued jobs).
var beforeServe func(*app.App)

// Shutdown deadlines (architecture 8.3); tests shorten them.
var (
	shutdownGrace = app.DefaultGrace
	shutdownCut   = app.DefaultCut
)

// newWebServer builds the web server from the app.
func newWebServer(a *app.App) (*web.Server, error) {
	return web.New(web.Deps{
		Config:    a.Config,
		DB:        a.Store,
		Now:       a.Clock.Now,
		Rand:      a.Rand,
		Logger:    a.Logger,
		Data:      a.Data,
		SpoolDir:  a.SpoolDir(),
		Media:     a.Media,
		Removals:  a.Removals,
		Uploads:   a.Uploads,
		JobsWake:  a.WakeJobs,
		Sessions:  a.Sessions,
		Demo:      a.Demo,
		Templates: templates.FS,
		Assets:    assets.FS,
		Public:    public.FS,
		ModTime:   binaryModTime(a.Clock.Now()),
		Auth:      a.Auth,
	})
}

// binaryModTime is the Last-Modified of the embedded assets and public
// files: the binary's own modification time, as PHP sends each file's. A
// binary that cannot be found uses the start time.
func binaryModTime(fallback time.Time) time.Time {
	exe, err := os.Executable()
	if err != nil {
		return fallback
	}
	info, err := os.Stat(exe)
	if err != nil {
		return fallback
	}
	return info.ModTime().UTC()
}

// maintenanceMarker is the file web checks on every request (8.4).
const maintenanceMarker = "maintenance"

// runMaintenance is `klog maintenance on|off` (architecture 8.4), in
// place of artisan down and up, with their messages (DownCommand.php,
// UpCommand.php). It needs no database, so it works while one is being
// replaced.
func runMaintenance(_ context.Context, env *environment, args []string) error {
	rest, err := parseFlags(flag.NewFlagSet("maintenance", flag.ContinueOnError), args, 1)
	if err != nil || (rest[0] != "on" && rest[0] != "off") {
		return errUsage
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		return err
	}
	defer root.Close()
	_, statErr := root.Stat(maintenanceMarker)
	wasDown := statErr == nil
	if rest[0] == "on" {
		f, err := root.OpenFile(maintenanceMarker, os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if wasDown {
			fmt.Fprintln(env.io.Out, "Maintenance mode options updated.")
		} else {
			fmt.Fprintln(env.io.Out, "Application is now in maintenance mode.")
		}
		return nil
	}
	if !wasDown {
		fmt.Fprintln(env.io.Out, "Application is already up.")
		return nil
	}
	if err := root.Remove(maintenanceMarker); err != nil {
		return err
	}
	fmt.Fprintln(env.io.Out, "Application is now live.")
	return nil
}

// runVersion prints the version, the Go version, the module versions and,
// when the configuration names a database, its schema version, read without
// migrating (architecture 4.3).
func runVersion(ctx context.Context, env *environment, args []string) error {
	if _, err := parseFlags(flag.NewFlagSet("version", flag.ContinueOnError), args, 0); err != nil {
		return err
	}
	out := env.io.Out
	fmt.Fprintf(out, "klog %s\n", Version)
	fmt.Fprintf(out, "go %s\n", runtime.Version())
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, m := range bi.Deps {
			fmt.Fprintf(out, "module %s %s\n", m.Path, m.Version)
		}
	}
	fmt.Fprintf(out, "schema supported %d\n", store.LatestVersion())
	cfg, err := env.config()
	if err != nil {
		fmt.Fprintln(out, "schema of the database: unknown (no valid configuration)")
		return nil
	}
	v, err := store.SchemaVersion(ctx, cfg.DatabasePath(), sqlite.Default)
	if err != nil {
		fmt.Fprintf(out, "schema of the database: unknown (%v)\n", err)
		return nil
	}
	fmt.Fprintf(out, "schema of the database %d\n", v)
	return nil
}

// runConfig is `klog config check`. It prints the configuration app runs
// with (app.Resolve), so a default app fills in shows as its value.
func runConfig(_ context.Context, env *environment, args []string) error {
	rest, err := parseFlags(flag.NewFlagSet("config", flag.ContinueOnError), args, 1)
	if err != nil || rest[0] != "check" {
		return errUsage
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	for _, kv := range app.Resolve(cfg).Describe() {
		fmt.Fprintf(env.io.Out, "%s=%s\n", kv[0], kv[1])
	}
	for _, w := range cfg.Warnings {
		fmt.Fprintf(env.io.Out, "warning: %s\n", w)
	}
	fmt.Fprintf(env.io.Out, "nginx client_max_body_size %d;\n", cfg.NginxBodySize())
	return nil
}

// runBackup is `klog backup DEST` (architecture 4.6). --media waits for
// phase 6, where the file removals and their lock exist.
func runBackup(ctx context.Context, env *environment, args []string) error {
	rest, err := parseFlags(flag.NewFlagSet("backup", flag.ContinueOnError), args, 1)
	if err != nil {
		return err
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	if err := store.Backup(ctx, sqlite.Default, cfg.DatabasePath(), rest[0]); err != nil {
		return err
	}
	fmt.Fprintf(env.io.Out, "Backed up %s to %s\n", cfg.DatabasePath(), rest[0])
	return nil
}

// runImport is `klog import-laravel` (architecture 14). The configuration
// supplies KLOG_SECRET, which seals the imported 2FA columns.
func runImport(ctx context.Context, env *environment, args []string) error {
	fs := flag.NewFlagSet("import-laravel", flag.ContinueOnError)
	from := fs.String("from", "", "the Laravel app's root folder")
	to := fs.String("to", "", "the new data folder")
	if _, err := parseFlags(fs, args, 0); err != nil || *from == "" || *to == "" {
		return errUsage
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	box, err := app.NewBox(cfg, app.SystemRandom)
	if err != nil {
		return err
	}
	rep, err := importer.Run(ctx, importer.Options{
		From: *from, To: *to, Box: box, Now: app.SystemClock{}.Now, Driver: sqlite.Default,
		ProcRoot: importer.DefaultProcRoot(),
	})
	if rep != nil {
		rep.Print(env.io.Out)
	}
	if err != nil {
		return err
	}
	if !rep.OK() {
		return errors.New("the import failed; see the report above")
	}
	return nil
}
