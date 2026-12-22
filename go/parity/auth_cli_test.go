package parity

import (
	"fmt"
	"strings"
	"testing"

	"github.com/diegovogel/klog/parity/harness"
)

// The user subcommands (artisan user:create, user:reset-password and
// user:change-role on PHP, klog user ... on Go), answered on stdin. The
// prompts are each app's own; the lines compared are PHP's messages, the
// exit status and the users rows.

func answerLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// wantCommand checks the exit status and that wantLine is on stdout, where
// PHP prints both its messages and its refusals; nothing is on stderr.
func wantCommand(t *testing.T, step, out, errOut string, code, wantCode int, wantLine string) {
	t.Helper()
	if code != wantCode || !strings.Contains(out, wantLine) || errOut != "" {
		t.Errorf("%s: exit %d (want %d), stdout lacks %q or stderr is not empty:\n%s\nstderr:\n%s", step, code, wantCode, wantLine, out, errOut)
	}
}

func TestAuth_UserCreateThenLogin(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "taken@example.test"})

	out, errOut, code := app.CommandInput(answerLines("Jane Doe", "jane@example.test", "secret123", "secret123", "admin"), "user:create")
	wantCommand(t, "create", out, errOut, code, 0, "User jane@example.test created.")
	if got := app.SQL("SELECT name, role, session_epoch FROM users WHERE email = 'jane@example.test'"); got != "Jane Doe|admin|0" {
		t.Errorf("the created row: %q", got)
	}
	c := app.NewClient(t)
	wantRedirect(t, c.Login("jane@example.test", "secret123"), "/")
	wantRedirect(t, c.Get(signedInProbe), "/")

	// The default role, from an empty answer.
	out, errOut, code = app.CommandInput(answerLines("Max", "max@example.test", "secret123", "secret123", ""), "user:create")
	wantCommand(t, "create with the default role", out, errOut, code, 0, "User max@example.test created.")
	if got := app.SQL("SELECT role FROM users WHERE email = 'max@example.test'"); got != "member" {
		t.Errorf("default role %q", got)
	}

	users := app.SQL("SELECT count(*) FROM users")
	out, errOut, code = app.CommandInput(answerLines("Jane Doe", "taken@example.test"), "user:create")
	wantCommand(t, "taken email", out, errOut, code, 1, "The email has already been taken.")
	out, errOut, code = app.CommandInput(answerLines("Jane Doe", "not an email"), "user:create")
	wantCommand(t, "invalid email", out, errOut, code, 1, "The email field must be a valid email address.")
	out, errOut, code = app.CommandInput(answerLines("Jane Doe", "new@example.test", "secret123", "different"), "user:create")
	wantCommand(t, "passwords differ", out, errOut, code, 1, "Passwords do not match.")
	if got := app.SQL("SELECT count(*) FROM users"); got != users {
		t.Errorf("a refused create wrote a user: %s users, was %s", got, users)
	}
}

func TestAuth_UserResetPasswordEndsSessions(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "ana@example.test", Password: "correct-horse"})
	backdate(t, app, id)

	remembered := app.NewClient(t)
	wantRedirect(t, loginRemembered(t, remembered, "ana@example.test", "correct-horse"), "/")
	cookie := rememberCookie(t, remembered)
	other := app.NewClient(t)
	wantRedirect(t, other.Login("ana@example.test", "correct-horse"), "/")
	before := snapshotUser(t, app, id)

	out, errOut, code := app.CommandInput(answerLines("nobody@example.test"), "user:reset-password")
	wantCommand(t, "unknown email", out, errOut, code, 1, "No user found with email nobody@example.test.")
	out, errOut, code = app.CommandInput(answerLines("ana@example.test", "new-secret-1234", "different"), "user:reset-password")
	wantCommand(t, "passwords differ", out, errOut, code, 1, "Passwords do not match.")
	wantEffects(t, "refused resets", before, snapshotUser(t, app, id))

	out, errOut, code = app.CommandInput(answerLines("ana@example.test", "new-secret-1234", "new-secret-1234"), "user:reset-password")
	wantCommand(t, "reset", out, errOut, code, 0, "Password updated for ana@example.test.")
	after := snapshotUser(t, app, id)
	wantEffects(t, "reset", before, after, fEpoch, fInvalidated, fToken, fUpdated, fPassword)
	if after[fEpoch] != "1" {
		t.Errorf("session_epoch %s, want 1", after[fEpoch])
	}

	wantRedirect(t, other.Get(signedInProbe), "/login")
	fresh := app.NewClient(t)
	wantRedirect(t, getWithCookie(t, app, fresh, signedInProbe, cookie), "/login")
	wantRedirect(t, app.NewClient(t).Login("ana@example.test", "correct-horse"), "/login")
	c := app.NewClient(t)
	wantRedirect(t, c.Login("ana@example.test", "new-secret-1234"), "/")
	wantRedirect(t, c.Get(signedInProbe), "/")
}

// A password set by hand ends a pending invite: its link is dead and its row
// gone, so the daily purge cannot delete the user with it.
func TestAuth_UserResetPasswordEndsAPendingInvite(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	id := app.CreateUser(harness.User{Email: "new@example.test"})
	token := strings.Repeat("a", 64)
	app.SQL(fmt.Sprintf(`INSERT INTO user_invites (user_id, token, expires_at, created_at, updated_at)
VALUES (%d, '%s', datetime('now', '+1 day'), datetime('now'), datetime('now'))`, id, token))
	c := app.NewClient(t)
	wantStatus(t, c.Get("/invites/"+token), 200)

	out, errOut, code := app.CommandInput(answerLines("new@example.test", "new-secret-1234", "new-secret-1234"), "user:reset-password")
	wantCommand(t, "reset", out, errOut, code, 0, "Password updated for new@example.test.")
	wantStatus(t, c.Get("/invites/"+token), 404)
	if got := app.SQL(fmt.Sprintf("SELECT count(*) FROM user_invites WHERE user_id = %d", id)); got != "0" {
		t.Errorf("%s invites left after the reset", got)
	}
}

func TestAuth_ChangeRoleLastAdmin(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	ana := app.CreateUser(harness.User{Email: "ana@example.test", Role: "admin"})
	app.CreateUser(harness.User{Email: "gone@example.test", Role: "admin", Deactivated: true})
	bea := app.CreateUser(harness.User{Email: "bea@example.test"})
	role := func(id int64) string { return app.SQL(fmt.Sprintf("SELECT role FROM users WHERE id = %d", id)) }

	out, errOut, code := app.CommandInput("", "user:change-role", "ana@example.test", "member")
	wantCommand(t, "last active admin", out, errOut, code, 1, "At least one admin must remain.")
	if got := role(ana); got != "admin" {
		t.Errorf("the last active admin became %s", got)
	}
	out, errOut, code = app.CommandInput("", "user:change-role", "ana@example.test", "wizard")
	wantCommand(t, "invalid role", out, errOut, code, 1, "Invalid role 'wizard'. Valid roles: admin, member.")
	out, errOut, code = app.CommandInput("", "user:change-role", "nobody@example.test", "admin")
	wantCommand(t, "unknown user", out, errOut, code, 1, "No user found with email nobody@example.test.")
	out, errOut, code = app.CommandInput("", "user:change-role", "ana@example.test", "admin")
	wantCommand(t, "same role", out, errOut, code, 0, "ana@example.test already has role admin.")

	out, errOut, code = app.CommandInput("", "user:change-role", "bea@example.test", "admin")
	wantCommand(t, "promote", out, errOut, code, 0, "Role for bea@example.test changed to admin.")
	out, errOut, code = app.CommandInput("", "user:change-role", "ana@example.test", "member")
	wantCommand(t, "demote with another admin", out, errOut, code, 0, "Role for ana@example.test changed to member.")
	if got := role(ana) + "," + role(bea); got != "member,admin" {
		t.Errorf("roles %s", got)
	}
}

// The user commands' messages go through Symfony's formatter, so a style
// tag typed in an email is read as markup, not printed.
func TestAuth_UserCommandMessagesAreFormatted(t *testing.T) {
	harness.GoFrom(t, 5)
	t.Parallel()
	app := harness.New(t, harness.Options{})
	app.CreateUser(harness.User{Email: "ana@example.test", Role: "admin"})
	out, errOut, code := app.CommandInput("", "user:change-role", "<fg=red>nobody@example.test</>", "admin")
	wantCommand(t, "unknown user", out, errOut, code, 1, "No user found with email nobody@example.test.\n")
	out, errOut, code = app.CommandInput("", "user:change-role", "ana@example.test", "<comment>wizard</comment>")
	wantCommand(t, "invalid role", out, errOut, code, 1, "Invalid role 'wizard'. Valid roles: admin, member.\n")
	out, errOut, code = app.CommandInput("", "user:change-role", "<info>ana@example.test</info>", "admin")
	wantCommand(t, "unknown user with tags", out, errOut, code, 1, "No user found with email ana@example.test.\n")
}

// The end of the input, and what PHP ends with an exception: both on stdout
// with exit 1, as artisan's console kernel renders it, and nothing written.
// PHP also reports each exception (the log and the error mail), which Go's
// CLI does from phase 10, so the quiet check is off.
func TestAuth_UserCreateEndOfInputAndExceptions(t *testing.T) {
	harness.GoFrom(t, 4)
	t.Parallel()
	app := harness.New(t, harness.Options{ErrorsExpected: true})

	out, errOut, code := app.CommandInput(answerLines("Jane", "j1@example.test", "secret123", "secret123"), "user:create")
	wantCommand(t, "role at the end of the input", out, errOut, code, 0, "User j1@example.test created.")
	if got := app.SQL("SELECT role FROM users WHERE email = 'j1@example.test'"); got != "member" {
		t.Errorf("role at the end of the input: %q", got)
	}

	users := app.SQL("SELECT count(*) FROM users")
	for _, c := range []struct{ step, stdin, line string }{
		{"nothing for the name", "", "Aborted."},
		{"refused roles, then the end", answerLines("Jane", "j2@example.test", "s", "s", "x", "y"), `Value "y" is invalid`},
		{"confirmation at the end", answerLines("Jane", "j3@example.test", "secret123"), "Passwords do not match."},
		{"passwords at the end", answerLines("Jane", "j4@example.test"), "NOT NULL constraint failed: users.password"},
		{"empty name", answerLines("", "j5@example.test", "secret123", "secret123", ""), "NOT NULL constraint failed: users.name"},
		{"NUL byte", answerLines("Jane", "j6@example.test", "a\x00b", "a\x00b", ""), "Bcrypt hashing not supported."},
		{"unterminated name", "Jane", "The email field is required."},
	} {
		out, errOut, code := app.CommandInput(c.stdin, "user:create")
		wantCommand(t, c.step, out, errOut, code, 1, c.line)
	}
	if got := app.SQL("SELECT count(*) FROM users"); got != users {
		t.Errorf("a refused create wrote a user: %s users, was %s", got, users)
	}
}
