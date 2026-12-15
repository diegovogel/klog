package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/importer"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
)

// runServe opens and migrates the database, then serves. Nothing is ported
// yet, so every request is an empty 404: the parity harness starts this
// binary and proves every unported test fails against it. It binds first and
// only then prints the address, so a caller that asked for port 0 learns
// the port this process holds (the harness's readiness protocol), and it
// logs nothing at start, since the harness fails on any other output.
func runServe(ctx context.Context, env *environment, args []string) error {
	if _, err := parseFlags(flag.NewFlagSet("serve", flag.ContinueOnError), args, 0); err != nil {
		return err
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{Migrate: true, LogOut: env.io.Err})
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings {
		a.Logger.Warn(w)
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		_ = a.Close(context.Background())
		return err
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(notFound),
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Fprintf(env.io.Out, "listening on http://%s\n", ln.Addr())

	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err = <-done:
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = srv.Shutdown(shutdown)
		if serveErr := <-done; err == nil && !errors.Is(serveErr, http.ErrServerClosed) {
			err = serveErr
		}
	}
	if closeErr := a.Close(context.Background()); err == nil {
		err = closeErr
	}
	return err
}

// notFound answers every request: nothing is ported yet.
func notFound(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusNotFound)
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

// runConfig is `klog config check`.
func runConfig(_ context.Context, env *environment, args []string) error {
	rest, err := parseFlags(flag.NewFlagSet("config", flag.ContinueOnError), args, 1)
	if err != nil || rest[0] != "check" {
		return errUsage
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	for _, kv := range cfg.Describe() {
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
