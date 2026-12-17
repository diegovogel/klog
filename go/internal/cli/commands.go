package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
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
// tmp/<pid>/, opens and migrates the database, then serves the web app. The
// lock comes first, so a second server on the same folder (an overlapping
// restart) refuses before it migrates or sweeps anything, and it is
// released last (app.Close). It binds first and only
// then prints the address, so a caller that asked for port 0 learns the
// port this process holds (the harness's readiness protocol), and it logs
// nothing at start but the request records, since the harness fails on any
// other output.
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
	srv, err := startServer(a)
	if err != nil {
		_ = a.Close(context.Background())
		return err
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		_ = a.Close(context.Background())
		return err
	}
	base, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	removals, stopRemovals := context.WithCancel(context.Background())
	removalsDone := make(chan struct{})
	go func() {
		defer close(removalsDone)
		a.Removals.Run(removals)
	}()
	hs := srv.HTTPServer(cfg.Listen)
	hs.BaseContext = func(net.Listener) context.Context { return base }
	fmt.Fprintf(env.io.Out, "listening on http://%s\n", ln.Addr())

	done := make(chan error, 1)
	go func() { done <- hs.Serve(ln) }()
	running := false
	select {
	case err = <-done:
	case <-ctx.Done():
		running = shutdown(hs, srv, cancelBase)
		if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
			err = serveErr
		}
	}
	stopRemovals()
	<-removalsDone
	drainRemovals(a)
	var closeErr error
	if running {
		a.Logger.Warn("requests were still running at shutdown; the WAL is left for the next open")
		closeErr = a.CloseRunning()
	} else {
		closeErr = a.Close(context.Background())
	}
	if err == nil {
		err = closeErr
	}
	return err
}

// startServer removes the work folders of processes that are gone
// (architecture 9.2) and builds the web server from the app. The caller
// holds the data folder's lock and its own work folder's. A folder the
// sweep could not remove is logged and left for the next sweep.
func startServer(a *app.App) (*web.Server, error) {
	rep := a.SweepTmp()
	for _, err := range rep.Errors {
		a.Logger.Warn("A work folder under tmp/ could not be swept", "error", err.Error())
	}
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

// Shutdown deadlines (architecture 8.3).
var (
	shutdownGrace = 20 * time.Second
	shutdownCut   = 5 * time.Second
)

// shutdown stops the HTTP server in the order of architecture 8.3 step 2:
// no new connections, then up to shutdownGrace for running requests; past
// that the connections are closed, the requests' context cancelled, and
// the in-flight group waited on for shutdownCut more. It reports whether
// requests were still running at the end.
func shutdown(hs *http.Server, srv *web.Server, cancelBase context.CancelFunc) bool {
	grace, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	if hs.Shutdown(grace) != nil {
		_ = hs.Close()
		cancelBase()
	}
	cut, cancelCut := context.WithTimeout(context.Background(), shutdownCut)
	defer cancelCut()
	return srv.Shutdown(cut) != nil
}

// removalsDrain is how long a stopping server waits for the removals a
// media backup deferred (architecture 8.3 step 3).
var removalsDrain = 5 * time.Second

// drainRemovals removes the deferred removals before the app closes, for
// up to removalsDrain; what is left is logged and lost (the files are
// extras no row names, and the upload cleanup sweeps chunk folders).
func drainRemovals(a *app.App) {
	ctx, cancel := context.WithTimeout(context.Background(), removalsDrain)
	defer cancel()
	if err := a.Removals.Drain(ctx); err != nil {
		a.Logger.Warn("Deferred file removals were not done before the stop",
			"names", a.Removals.Pending(), "error", err.Error())
	}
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
