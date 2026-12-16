package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/diegovogel/klog/internal/app"
	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/validate"
)

// runUser is `klog user create`, `klog user reset-password` and `klog user
// change-role EMAIL ROLE` (architecture 12), in place of CreateUserCommand,
// ResetPasswordCommand and ChangeUserRoleCommand. They open the database
// without the data folder's lock and without migrating, as artisan does, so
// they run beside a live server.
func runUser(ctx context.Context, env *environment, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	want := map[string]int{"create": 0, "reset-password": 0, "change-role": 2}
	n, ok := want[args[0]]
	if !ok {
		return errUsage
	}
	operands, err := parseFlags(flag.NewFlagSet("user "+args[0], flag.ContinueOnError), args[1:], n)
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
	err = userCommand(ctx, a, env.io, args[0], operands)
	if closeErr := a.Close(context.Background()); err == nil {
		err = closeErr
	}
	return err
}

// userCommand runs one user subcommand against an open app.
func userCommand(ctx context.Context, a *app.App, stdio IO, name string, operands []string) error {
	p := newPrompter(ctx, stdio)
	var err error
	switch name {
	case "create":
		err = userCreate(ctx, a, p)
	case "reset-password":
		err = userResetPassword(ctx, a, p)
	case "change-role":
		err = userChangeRole(ctx, a, stdio.Out, operands[0], operands[1])
	default:
		return errUsage
	}
	// What the hashed cast and the INSERT throw in PHP (Laravel's
	// "Bcrypt hashing not supported.", "Could not verify the hashed value's
	// configuration.", SQLite's NOT NULL) ends the command as PHP's
	// exception does.
	var notNull auth.NotNullError
	if errors.Is(err, auth.ErrNulByte) || errors.Is(err, auth.ErrHashConfig) || errors.As(err, &notNull) {
		return thrown(err.Error())
	}
	return err
}

// failure is a command's refusal: PHP's $this->error line, printed as it is
// (no "klog user:" prefix) on stdout, where Laravel's error() writes it,
// with exit status 1.
type failure string

func (f failure) Error() string { return string(f) }

// thrown is what PHP ends with an exception rather than a refusal: printed
// as it is on stdout, where Laravel's console kernel renders an uncaught
// exception (on the command's output, not Symfony's error output), with
// exit status 1.
type thrown string

func (f thrown) Error() string { return string(f) }

// userCreate is CreateUserCommand: name, then the email (required, email,
// unique:users,email; the first message ends the command), then the
// password twice, then the role (member by default).
func userCreate(ctx context.Context, a *app.App, p *prompter) error {
	name, err := p.ask("Name")
	if err != nil {
		return err
	}
	email, err := p.ask("Email")
	if err != nil {
		return err
	}
	if msg, err := createEmailError(ctx, a.Store, email); err != nil || msg != "" {
		if err == nil {
			err = failure(msg)
		}
		return err
	}
	password, err := p.secret("Password")
	if err != nil {
		return err
	}
	confirmation, err := p.secret("Confirm password")
	if err != nil {
		return err
	}
	if password != confirmation {
		return failure("Passwords do not match.")
	}
	role, err := p.choice("Role", []string{string(store.RoleAdmin), string(store.RoleMember)}, string(store.RoleMember))
	if err != nil {
		return err
	}
	// An empty name or password is PHP's null: CreateUser refuses it after
	// the hashed cast, with SQLite's NOT NULL words, as PHP's insert fails.
	if _, err := a.Auth.CreateUser(ctx, auth.NewUser{Name: name, Email: email, Password: password, Role: store.UserRole(role)}); err != nil {
		return err
	}
	fmt.Fprintf(p.out, "User %s created.\n", email)
	return nil
}

// createEmailError is the first message of CreateUserCommand's email rules,
// or "" when the email passes them.
func createEmailError(ctx context.Context, db *store.DB, email string) (string, error) {
	var lookupErr error
	in := validate.Input{}
	if email != "" {
		in.Set("email", validate.StringValue(email))
	}
	v := validate.New(in)
	v.Field("email", validate.Required, validate.Email, validate.Unique(func(val validate.Value) bool {
		_, taken, err := store.UserByEmail(ctx, db.Read(), val.Str)
		if err != nil {
			lookupErr = err
		}
		return !taken
	}))
	errs := v.Errors()
	if lookupErr != nil {
		return "", lookupErr
	}
	return errs.First("email"), nil
}

// userResetPassword is ResetPasswordCommand: the email (an unknown one ends
// the command before any password is asked), the new password twice, then
// User::changePassword with no session to keep.
func userResetPassword(ctx context.Context, a *app.App, p *prompter) error {
	email, err := p.ask("Email")
	if err != nil {
		return err
	}
	u, ok, err := store.UserByEmail(ctx, a.Store.Read(), email)
	if err != nil {
		return err
	}
	if !ok {
		return failure("No user found with email " + email + ".")
	}
	password, err := p.secret("New password")
	if err != nil {
		return err
	}
	confirmation, err := p.secret("Confirm new password")
	if err != nil {
		return err
	}
	if password != confirmation {
		return failure("Passwords do not match.")
	}
	// PHP passes the null of an empty answer to changePassword(string), a
	// TypeError (exit 1, nothing written); Go says it with the NOT NULL
	// line of user create.
	if password == "" {
		return auth.NotNullError{Column: "password"}
	}
	if err := a.Auth.ResetPassword(ctx, u.ID, password); err != nil {
		return err
	}
	fmt.Fprintf(p.out, "Password updated for %s.\n", email)
	return nil
}

// userChangeRole is ChangeUserRoleCommand, in its order: the role, the
// user, the same role (exit 0, checked before the Write as PHP does), then
// auth.ChangeRole with the last-admin guard.
func userChangeRole(ctx context.Context, a *app.App, out io.Writer, email, roleValue string) error {
	role, err := store.ParseUserRole(roleValue)
	if err != nil {
		return failure(fmt.Sprintf("Invalid role '%s'. Valid roles: %s, %s.", roleValue, store.RoleAdmin, store.RoleMember))
	}
	u, ok, err := store.UserByEmail(ctx, a.Store.Read(), email)
	if err != nil {
		return err
	}
	if !ok {
		return failure("No user found with email " + email + ".")
	}
	if u.Role == role {
		fmt.Fprintf(out, "%s already has role %s.\n", email, role)
		return nil
	}
	if _, err := a.Auth.ChangeRole(ctx, u.ID, role); err != nil {
		if errors.Is(err, auth.ErrLastAdmin) {
			return failure(err.Error())
		}
		return err
	}
	fmt.Fprintf(out, "Role for %s changed to %s.\n", email, role)
	return nil
}

// errAborted is Symfony's MissingInputException: the input ended before an
// answer.
var errAborted = thrown("Aborted.")

// prompter asks the questions of Symfony's QuestionHelper: one line per
// answer, trimmed as PHP's trim() trims, an empty line meaning the default.
// A password is read with the terminal's echo off when stdin is one, and as
// a plain line otherwise (architecture 12).
//
// The end of the input follows PHP's feof: a read that finds nothing at all
// is "Aborted." and marks the input ended, and every later read answers an
// empty line without a word. So a password question never aborts (Laravel's
// secret falls back to a plain read, which then answers empty), a question
// after the input ended takes its default, and the role question at the
// end of the input takes its default (QuestionHelper::ask falls back to it)
// unless a value was refused before, whose refusal then ends the command.
type prompter struct {
	ctx   context.Context
	in    *bufio.Reader
	out   io.Writer
	stdio IO
	ended bool
}

func newPrompter(ctx context.Context, stdio IO) *prompter {
	return &prompter{ctx: ctx, in: bufio.NewReader(stdio.In), out: stdio.Out, stdio: stdio}
}

// ask is $this->ask(label): "" stands for PHP's null.
func (p *prompter) ask(label string) (string, error) {
	fmt.Fprintf(p.out, "%s: ", label)
	return p.line()
}

// secret is $this->secret(label).
func (p *prompter) secret(label string) (string, error) {
	fmt.Fprintf(p.out, "%s: ", label)
	if p.stdio.IsTerminal == nil || !p.stdio.IsTerminal() {
		return p.hidden()
	}
	f, ok := p.stdio.In.(interface{ Fd() uintptr })
	if !ok {
		return p.hidden()
	}
	restore, err := echoOff(f.Fd())
	if err != nil {
		return "", err
	}
	defer restore()
	v, err := p.hidden()
	// The Enter that ended the line was not echoed.
	fmt.Fprintln(p.out)
	return v, err
}

// hidden reads a password: the end of the input is an empty answer, not
// "Aborted.", as Laravel's secret (hidden fallback on) reads it.
func (p *prompter) hidden() (string, error) {
	v, err := p.line()
	if errors.Is(err, errAborted) {
		return "", nil
	}
	return v, err
}

// choice is $this->choice(label, options, default): an option's value or its
// index, or an empty line for the default. Anything else is refused with
// Symfony's message and asked again. When the input ends, the last refusal
// ends the command, or with none the default is the answer
// (QuestionHelper::validateAttempts and ask).
func (p *prompter) choice(label string, options []string, def string) (string, error) {
	var refused error
	for {
		fmt.Fprintf(p.out, "%s (%s) [%s]: ", label, strings.Join(options, ", "), def)
		v, err := p.line()
		if errors.Is(err, errAborted) {
			if refused != nil {
				return "", refused
			}
			return def, nil
		}
		if err != nil {
			return "", err
		}
		if v == "" {
			return def, nil
		}
		if slices.Contains(options, v) {
			return v, nil
		}
		if i, err := strconv.Atoi(v); err == nil && strconv.Itoa(i) == v && i >= 0 && i < len(options) {
			return options[i], nil
		}
		// SymfonyStyle writes the error block to the command's output,
		// stdout.
		refused = thrown(fmt.Sprintf("Value \"%s\" is invalid", v))
		fmt.Fprintln(p.out, refused)
	}
}

// line reads one answer. Reading stops when the context ends (SIGINT), so
// the caller's deferred echo restore runs.
func (p *prompter) line() (string, error) {
	if p.ended {
		return "", nil
	}
	type result struct {
		s   string
		err error
	}
	done := make(chan result, 1)
	go func() {
		s, err := p.in.ReadString('\n')
		done <- result{s, err}
	}()
	select {
	case <-p.ctx.Done():
		return "", p.ctx.Err()
	case r := <-done:
		if errors.Is(r.err, io.EOF) {
			p.ended = true
			if r.s == "" {
				return "", errAborted
			}
		} else if r.err != nil {
			return "", r.err
		}
		return strings.Trim(r.s, phpTrimSet), nil
	}
}

// phpTrimSet is what PHP's trim() removes by default.
const phpTrimSet = " \t\n\r\x00\x0B"
