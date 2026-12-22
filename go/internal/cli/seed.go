package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/seed"
	"github.com/diegovogel/klog/internal/store"
)

// runSeed is `klog seed [--force]` (architecture 12), in place of db:seed on
// a developer's database. PHP asks only in production; klog has no
// environment name, so it always asks unless --force (D137). Like the user
// commands it runs beside a live server.
func runSeed(ctx context.Context, env *environment, args []string) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	force := fs.Bool("force", false, "do not ask for confirmation")
	if _, err := parseFlags(fs, args, 0); err != nil {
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
	return guarded(ctx, a, env.name, a.CloseRunning, func() error { return seedData(ctx, a, env.io, *force) })
}

func seedData(ctx context.Context, a *app.App, stdio IO, force bool) error {
	db := a.Store.Read()
	// PHP's seeder dies on the unique index here, its first write.
	if _, exists, err := store.UserByEmail(ctx, db, seed.AdminEmail); err != nil {
		return err
	} else if exists {
		return printed("The seeder's administrator already exists, so this database was seeded before. Nothing was written.")
	}
	users, err := store.CountRows(ctx, db, "users")
	if err != nil {
		return err
	}
	memories, err := store.CountRows(ctx, db, "memories")
	if err != nil {
		return err
	}
	fmt.Fprintf(stdio.Out, "This adds test data, and an administrator with a published password, to %s (%d users, %d memories).\n",
		a.Config.DatabasePath(), users, memories)
	if !force {
		if err := confirmed(ctx, stdio); err != nil {
			return err
		}
	}
	fmt.Fprintln(stdio.Out, "Seeding database.")
	return seed.Dev(ctx, a.Store, a.SeedDeps())
}

// confirmed asks artisan's ConfirmableTrait question. Any answer but yes, the
// end of input included, ends the command.
func confirmed(ctx context.Context, stdio IO) error {
	out := &consoleWriter{w: stdio.Out, f: &consoleFormatter{env: stdio.Env}}
	yes, err := newPrompter(ctx, stdio).confirm(out, "Are you sure you want to run this command?")
	if err == nil && !yes {
		err = printed("Command cancelled.")
	}
	return err
}
