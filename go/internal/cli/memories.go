package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/memories"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// runMemories is `klog memories delete [--before=DATE] [--force] [-n]`
// (architecture 12), in place of memory:delete (DeleteMemoriesCommand.php).
// Like the user commands it opens the database without the data folder's
// lock and without migrating, as artisan does, so it runs beside a live
// server.
func runMemories(ctx context.Context, env *environment, args []string) error {
	if len(args) == 0 || args[0] != "delete" {
		return errUsage
	}
	opts, err := parseDeleteArgs(args[1:])
	if err != nil {
		return err
	}
	cfg, err := env.config()
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{LogOut: env.io.Err})
	if err != nil {
		return err
	}
	err = memoriesDelete(ctx, a, env.io, opts)
	// A removal a media backup deferred waits for it here, as long as the
	// command runs.
	if drainErr := a.Removals.Drain(ctx); err == nil {
		err = drainErr
	}
	if closeErr := a.Close(context.Background()); err == nil {
		err = closeErr
	}
	return err
}

// deleteOptions are memory:delete's options: --before, --force, and
// artisan's global --no-interaction (-n).
type deleteOptions struct {
	before        string
	force         bool
	noInteraction bool
}

// parseDeleteArgs reads the options; an unknown option, a missing value
// or an operand is a usage error.
func parseDeleteArgs(args []string) (deleteOptions, error) {
	var o deleteOptions
	fs := flag.NewFlagSet("memories delete", flag.ContinueOnError)
	fs.StringVar(&o.before, "before", "", "only memories dated before this value (Y-m-d)")
	fs.BoolVar(&o.force, "force", false, "remove the rows and their files for good")
	fs.BoolVar(&o.noInteraction, "no-interaction", false, "do not ask for confirmation")
	fs.BoolVar(&o.noInteraction, "n", false, "do not ask for confirmation")
	if _, err := parseFlags(fs, args, 0); err != nil {
		return deleteOptions{}, err
	}
	return o, nil
}

// memoriesDelete is DeleteMemoriesCommand::handle. Every line goes to
// stdout through Symfony's formatter (consoleFormatter), uncoloured.
//
// --before filters only when PHP reads it as true: "" and "0" mean every
// memory, and the scope "all". A before SQLite reads as a number matches
// nothing (D65, store.MemoriesForDelete). Unless -n, the question is
// printed and a line read whether or not stdin is a terminal (Symfony never
// checks). The memories are read again after the answer, as lazyById
// queries again, and each is deleted in id order (D61 fixed) before its
// line is printed, so a NULL memory_date ends the command after deleting
// that memory, as PHP's format() on null does (D63). Go reads them in one
// query where lazyById reads pages of 1,000, which is the same set unless
// memories change during the run.
//
// SHELL_VERBOSITY is not read (nor -q, which no klog command takes). Below
// 0, PHP turns interaction off and prints nothing, so without -n it
// deletes nothing; Go asks the question instead, so it never deletes more.
func memoriesDelete(ctx context.Context, a *app.App, stdio IO, o deleteOptions) error {
	out := &consoleWriter{w: stdio.Out, f: &consoleFormatter{env: stdio.Env}}
	var before *string
	if o.before != "" && o.before != "0" {
		before = &o.before
	}
	found, err := store.MemoriesForDelete(ctx, a.Store.Read(), before)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return out.writeln("<info>No memories found matching the criteria.</info>")
	}
	action, scope := "delete", "all"
	if o.force {
		action = "permanently delete"
	}
	if before != nil {
		scope = "before " + *before
	}
	if !o.noInteraction {
		question := fmt.Sprintf("This will %s %d memories (%s) and their media/clippings. Continue?", action, len(found), scope)
		yes, err := newPrompter(ctx, stdio).confirm(out, question)
		if err != nil {
			return err
		}
		if !yes {
			return out.writeln("<info>Cancelled.</info>")
		}
	}

	found, err = store.MemoriesForDelete(ctx, a.Store.Read(), before)
	if err != nil {
		return err
	}
	d := memories.Deps{DB: a.Store, Data: a.Data, Now: a.Clock.Now, Rand: a.Rand, Logger: a.Logger, Removals: a.Removals}
	deleted := 0
	for _, m := range found {
		if o.force {
			_, err = memories.ForceDelete(ctx, d, m.ID)
		} else {
			err = memories.Delete(ctx, d, m.ID)
		}
		// A memory a server deleted meanwhile is reported as deleted, as
		// PHP's update of a row it already loaded is.
		if err != nil && !errors.Is(err, store.ErrNoMemory) {
			return err
		}
		date, err := deleteLineDate(m, a.Clock.Now())
		if err != nil {
			return err
		}
		if err := out.writeln("  Deleted: " + m.Title.V + " (" + date + ")"); err != nil {
			return err
		}
		deleted++
	}
	return out.writeln("<info>Done. " + strconv.Itoa(deleted) + " memories deleted.</info>")
}

// deleteLineDate is $memory->memory_date->format('Y-m-d'): asDateTime over
// the stored text (validate.ParseStoredDateTime), with PHP's "Y" (at least
// four digits, "-" before a year BCE). A NULL date is PHP's Error on null
// (D63). A date asDateTime cannot read is Carbon's InvalidFormatException
// in PHP, whose words Go does not reproduce: it ends the command with exit
// 1 too, on stderr.
func deleteLineDate(m store.Memory, now time.Time) (string, error) {
	if !m.MemoryDate.Valid {
		return "", printed("Call to a member function format() on null")
	}
	t, ok := validate.ParseStoredDateTime(m.MemoryDate.V, now)
	if !ok {
		return "", fmt.Errorf("memory %d: could not parse the memory_date %q", m.ID, m.MemoryDate.V)
	}
	return validate.PHPYear(t) + t.Format("-01-02"), nil
}

// consoleWriter is artisan's output: each message through the formatter,
// then written.
type consoleWriter struct {
	w io.Writer
	f *consoleFormatter
}

func (c *consoleWriter) write(msg string) error {
	s, err := c.f.format(msg)
	if err != nil {
		return err
	}
	_, err = io.WriteString(c.w, s)
	return err
}

func (c *consoleWriter) writeln(msg string) error {
	return c.write(msg + "\n")
}

// confirm is $this->confirm($question) with its default, no
// (SymfonyStyle::askQuestion with a ConfirmationQuestion): a blank line
// first (nothing was written before), the question, " > ", then one line
// read as QuestionHelper::doReadInput reads it (byte by byte up to "\n",
// with no length limit), then trimmed. An answer is yes when it starts
// with "y" in either case. When the input ends before a line, the answer
// is the default and no newline
// follows, so "Cancelled." comes right after " > " (MissingInputException
// turns interaction off, and askQuestion then writes no newline).
func (p *prompter) confirm(out *consoleWriter, question string) (bool, error) {
	if err := out.write("\n"); err != nil {
		return false, err
	}
	if err := out.writeln(" <info>" + question + " (yes/no)</info> [<comment>no</comment>]:"); err != nil {
		return false, err
	}
	if err := out.write(" > "); err != nil {
		return false, err
	}
	answer, err := p.line()
	if errors.Is(err, errAborted) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := out.write("\n"); err != nil {
		return false, err
	}
	return answer != "" && (answer[0] == 'y' || answer[0] == 'Y'), nil
}
