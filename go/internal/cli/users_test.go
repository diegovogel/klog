package cli

import (
	"bytes"
	"context"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// userRun runs one user subcommand against the test app with stdin as the
// answers, as Main would report it.
func userRun(t *testing.T, a *testkit.App, stdin, name string, operands ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	stdio := IO{In: strings.NewReader(stdin), Out: &o, Err: &e}
	code = exitCode(stdio, "user", userCommand(context.Background(), a.App, stdio, name, operands))
	return code, o.String(), e.String()
}

// answers is one line per question.
func answers(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func userByEmail(t *testing.T, a *testkit.App, email string) (store.User, bool) {
	t.Helper()
	u, ok, err := store.UserByEmail(context.Background(), a.Store.Read(), email)
	if err != nil {
		t.Fatal(err)
	}
	return u, ok
}

func checkPassword(t *testing.T, a *testkit.App, email, pw string) bool {
	t.Helper()
	u, ok := userByEmail(t, a, email)
	if !ok {
		t.Fatalf("no user %s", email)
	}
	return a.Auth().CheckPassword(context.Background(), u, pw)
}

// wantRun checks the exit status and that wantLine is a line of stdout,
// where PHP prints both its messages and its refusals ($this->info,
// $this->error).
func wantRun(t *testing.T, code int, out, errOut string, wantCode int, wantLine string) {
	t.Helper()
	if code != wantCode || !strings.Contains(out, wantLine+"\n") {
		t.Errorf("exit %d (want %d), out %q, err %q; want the line %q on stdout", code, wantCode, out, errOut, wantLine)
	}
}

// wantThrown checks exit 1 with wantLine ending stdout and nothing on
// stderr: Laravel's console kernel renders an exception PHP does not catch
// on the command's output.
func wantThrown(t *testing.T, code int, out, errOut string, wantLine string) {
	t.Helper()
	if code != 1 || !strings.HasSuffix(out, wantLine+"\n") || errOut != "" {
		t.Errorf("exit %d, out %q, err %q; want the line %q last on stdout", code, out, errOut, wantLine)
	}
}

func TestUserCommands_UserCreate_ShouldCreateAMemberByDefault(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("Jane Doe", "jane@example.com", "secret123", "secret123", "member"), "create")
	wantRun(t, code, out, errOut, 0, "User jane@example.com created.")
	u, ok := userByEmail(t, a, "jane@example.com")
	if !ok || u.Name != "Jane Doe" || u.Role != store.RoleMember || !a.Auth().CheckPassword(context.Background(), u, "secret123") {
		t.Errorf("user %+v (found %v)", u, ok)
	}
}

func TestUserCommands_UserCreate_ShouldCreateAnAdminWhenSelected(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("Jane Doe", "jane@example.com", "secret123", "secret123", "admin"), "create")
	wantRun(t, code, out, errOut, 0, "User jane@example.com created.")
	if u, _ := userByEmail(t, a, "jane@example.com"); u.Role != store.RoleAdmin {
		t.Errorf("role %q", u.Role)
	}
}

func TestUserCommands_UserCreate_ShouldFailWhenPasswordsDoNotMatch(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("Jane Doe", "jane@example.com", "secret123", "different"), "create")
	wantRun(t, code, out, errOut, 1, "Passwords do not match.")
	if _, ok := userByEmail(t, a, "jane@example.com"); ok {
		t.Error("the user was created")
	}
}

func TestUserCommands_UserCreate_ShouldFailWhenEmailIsAlreadyTaken(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	// Only two answers: the command stops before asking for a password.
	code, out, errOut := userRun(t, a, answers("Jane Doe", "taken@example.com"), "create")
	wantRun(t, code, out, errOut, 1, "The email has already been taken.")
	if strings.Contains(out, "Password") {
		t.Errorf("asked for a password: %q", out)
	}
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM users WHERE email = 'taken@example.com'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d users (%v)", n, err)
	}
}

func TestUserCommands_UserCreate_ShouldFailWhenEmailIsTakenInOtherLetterCase(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "taken@example.com", store.RoleMember)
	code, out, errOut := userRun(t, a, answers("Jane Doe", "Taken@Example.com"), "create")
	wantRun(t, code, out, errOut, 1, "The email has already been taken.")
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM users`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d users (%v)", n, err)
	}
}

func TestUserCommands_UserResetPassword_ShouldResetThePasswordForAnExistingUser(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "jane@example.com", store.RoleMember)
	code, out, errOut := userRun(t, a, answers("jane@example.com", "newpassword", "newpassword"), "reset-password")
	wantRun(t, code, out, errOut, 0, "Password updated for jane@example.com.")
	if !checkPassword(t, a, "jane@example.com", "newpassword") {
		t.Error("the new password does not match")
	}
}

func TestUserCommands_UserResetPassword_ShouldFailWhenPasswordsDoNotMatch(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "jane@example.com", store.RoleMember, testkit.Password("original"))
	code, out, errOut := userRun(t, a, answers("jane@example.com", "newpassword", "different"), "reset-password")
	wantRun(t, code, out, errOut, 1, "Passwords do not match.")
	if !checkPassword(t, a, "jane@example.com", "original") {
		t.Error("the password changed")
	}
}

func TestUserCommands_UserResetPassword_ShouldFailWhenUserDoesNotExist(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("nobody@example.com"), "reset-password")
	wantRun(t, code, out, errOut, 1, "No user found with email nobody@example.com.")
	if strings.Contains(out, "New password") {
		t.Errorf("asked for a password: %q", out)
	}
}

func TestUserCommands_UserChangeRole_ShouldPromoteAMemberToAdmin(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "jane@example.com", store.RoleMember)
	code, out, errOut := userRun(t, a, "", "change-role", "jane@example.com", "admin")
	wantRun(t, code, out, errOut, 0, "Role for jane@example.com changed to admin.")
	if got := a.User(t, u.ID).Role; got != store.RoleAdmin {
		t.Errorf("role %q", got)
	}
}

func TestUserCommands_UserChangeRole_ShouldDemoteAnAdminToMember(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "other@example.com", store.RoleAdmin)
	u := a.CreateUser(t, "jane@example.com", store.RoleAdmin)
	code, out, errOut := userRun(t, a, "", "change-role", "jane@example.com", "member")
	wantRun(t, code, out, errOut, 0, "Role for jane@example.com changed to member.")
	if got := a.User(t, u.ID).Role; got != store.RoleMember {
		t.Errorf("role %q", got)
	}
}

func TestUserCommands_UserChangeRole_ShouldFailWhenUserDoesNotExist(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, "", "change-role", "nobody@example.com", "admin")
	wantRun(t, code, out, errOut, 1, "No user found with email nobody@example.com.")
}

func TestUserCommands_UserChangeRole_ShouldFailWhenRoleIsInvalid(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "jane@example.com", store.RoleMember)
	code, out, errOut := userRun(t, a, "", "change-role", "jane@example.com", "wizard")
	wantRun(t, code, out, errOut, 1, "Invalid role 'wizard'. Valid roles: admin, member.")
}

func TestUserCommands_UserChangeRole_ShouldRefuseToDemoteTheLastActiveAdmin(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "jane@example.com", store.RoleAdmin)
	a.CreateUser(t, "gone@example.com", store.RoleAdmin, testkit.Deactivated())
	code, out, errOut := userRun(t, a, "", "change-role", "jane@example.com", "member")
	wantRun(t, code, out, errOut, 1, "At least one admin must remain.")
	if got := a.User(t, u.ID).Role; got != store.RoleAdmin {
		t.Errorf("role %q", got)
	}
}

func TestUserCommands_UserChangeRole_ShouldBeANoOpWhenTheUserAlreadyHasTheRequestedRole(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "jane@example.com", store.RoleAdmin)
	code, out, errOut := userRun(t, a, "", "change-role", "jane@example.com", "admin")
	wantRun(t, code, out, errOut, 0, "jane@example.com already has role admin.")
	if got := a.User(t, u.ID); got.UpdatedAt != u.UpdatedAt {
		t.Errorf("updated_at moved from %v to %v", u.UpdatedAt, got.UpdatedAt)
	}
}

func TestSettingsHardening_DoesNotPrintADatabaseErrorAsARoleRefusal(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "m@example.com", store.RoleMember)
	err := a.Store.Write(context.Background(), func(tx *store.Tx) error {
		_, err := tx.ExecContext(tx.Context(),
			"CREATE TRIGGER refuse BEFORE UPDATE ON users BEGIN SELECT RAISE(ABORT, 'secret detail'); END")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := userRun(t, a, "", "change-role", "m@example.com", "admin")
	// A refusal goes to stdout as it is; an error names the command on stderr.
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "klog ") || !strings.Contains(errOut, "secret detail") {
		t.Errorf("exit %d, out %q, err %q", code, out, errOut)
	}
	if a.User(t, u.ID).Role != store.RoleMember {
		t.Error("the role changed")
	}
}

// signInOnTheWeb logs u in with a password and returns that browser.
func signInOnTheWeb(t *testing.T, a *testkit.App, email, pw string) *testkit.Client {
	t.Helper()
	cl := a.Client(t)
	cl.Post("/login", url.Values{"email": {email}, "password": {pw}}).RedirectsTo("/")
	cl.Get("/").Status(200)
	return cl
}

const deviceToken = "device-token"

func TestSessionEpoch_UserResetPassword_KillsExistingSessionsRememberCookiesAndRememberedDevices(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "jane@example.com", store.RoleMember, testkit.Password("old-pass-123"),
		testkit.RememberToken("old-recaller"), testkit.RememberedDevice(deviceToken, testkit.Start.Add(10*24*time.Hour)))
	device := signInOnTheWeb(t, a, "jane@example.com", "old-pass-123")

	code, out, errOut := userRun(t, a, answers("jane@example.com", "new-secret-1234", "new-secret-1234"), "reset-password")
	wantRun(t, code, out, errOut, 0, "Password updated for jane@example.com.")

	fresh := a.User(t, u.ID)
	if !a.Auth().CheckPassword(context.Background(), fresh, "new-secret-1234") || fresh.SessionEpoch != 1 || !fresh.SessionInvalidatedAt.Valid ||
		fresh.RememberToken.V == "old-recaller" {
		t.Errorf("after the reset: %+v", fresh)
	}
	var devices int
	if err := a.Store.Read().QueryRowContext(context.Background(),
		`SELECT count(*) FROM two_factor_remembered_devices WHERE user_id = ?`, u.ID).Scan(&devices); err != nil || devices != 0 {
		t.Errorf("%d remembered devices (%v)", devices, err)
	}
	device.Get("/").RedirectsTo("/login")
	device.Get("/").RedirectsTo("/login") // a guest now
}

func TestSessionEpoch_UserResetPassword_VoidsARememberCookieIssuedBeforeTheReset(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "jane@example.com", store.RoleMember, testkit.Password("old-pass-123"), testkit.RememberToken("old-recaller"))
	recaller := a.Auth().RememberValue(a.User(t, u.ID))

	before := a.Client(t)
	before.SetCookie(auth.RememberCookie, recaller)
	before.Get("/").Status(200) // the cookie signs in

	code, out, errOut := userRun(t, a, answers("jane@example.com", "new-secret-1234", "new-secret-1234"), "reset-password")
	wantRun(t, code, out, errOut, 0, "Password updated for jane@example.com.")

	after := a.Client(t)
	after.SetCookie(auth.RememberCookie, recaller)
	after.Get("/").RedirectsTo("/login")
}

// The answers are lines trimmed as PHP's trim() trims; a role is also
// picked by its index, an empty line takes the default, and a value that is
// neither is asked again.
func TestUserCreate_AnswersAsSymfonyReadsThem(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("  Jane Doe\t", " jane@example.com ", " secret123 ", "secret123", "wizard", "0"), "create")
	wantRun(t, code, out, errOut, 0, "User jane@example.com created.")
	if !strings.Contains(out, `Value "wizard" is invalid`) {
		t.Errorf("no refusal of the bad choice: %q", out)
	}
	u, _ := userByEmail(t, a, "jane@example.com")
	if u.Name != "Jane Doe" || u.Role != store.RoleAdmin || !a.Auth().CheckPassword(context.Background(), u, "secret123") {
		t.Errorf("user %+v", u)
	}

	code, out, errOut = userRun(t, a, answers("Max", "max@example.com", "secret123", "secret123", ""), "create")
	wantRun(t, code, out, errOut, 0, "User max@example.com created.")
	if u, _ := userByEmail(t, a, "max@example.com"); u.Role != store.RoleMember {
		t.Errorf("the default role is %q", u.Role)
	}
}

// Input that ends before an answer is Symfony's "Aborted." (exit 1), and an
// empty email gets the required message before any password question.
func TestUserCreate_EndOfInputAndEmptyAnswers(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("Jane Doe"), "create")
	wantThrown(t, code, out, errOut, "Aborted.")

	code, out, errOut = userRun(t, a, answers("Jane Doe", ""), "create")
	wantRun(t, code, out, errOut, 1, "The email field is required.")

	code, out, errOut = userRun(t, a, answers("Jane Doe", "not an email"), "create")
	wantRun(t, code, out, errOut, 1, "The email field must be a valid email address.")

	// PHP's ask answers null to an empty line, and users.name is NOT NULL.
	code, out, errOut = userRun(t, a, answers("", "jane@example.com", "secret123", "secret123", ""), "create")
	wantThrown(t, code, out, errOut, "NOT NULL constraint failed: users.name")
	if _, ok := userByEmail(t, a, "jane@example.com"); ok {
		t.Error("a user without a name was created")
	}
}

// A NUL byte in a password is Laravel's "Bcrypt hashing not supported."
// (exit 1, nothing written); a password over 72 bytes is hashed on its
// first 72, as password_hash does.
func TestUserResetPassword_NulByteAndLongPasswords(t *testing.T) {
	a := testkit.New(t)
	u := a.CreateUser(t, "jane@example.com", store.RoleMember, testkit.Password("original"))
	code, out, errOut := userRun(t, a, answers("jane@example.com", "new\x00pass", "new\x00pass"), "reset-password")
	wantThrown(t, code, out, errOut, "Bcrypt hashing not supported.")
	if got := a.User(t, u.ID); got.SessionEpoch != 0 || !a.Auth().CheckPassword(context.Background(), got, "original") {
		t.Errorf("the failed reset wrote the row: %+v", got)
	}

	long := strings.Repeat("p", 100)
	code, out, errOut = userRun(t, a, answers("jane@example.com", long, long), "reset-password")
	wantRun(t, code, out, errOut, 0, "Password updated for jane@example.com.")
	if !checkPassword(t, a, "jane@example.com", long[:72]+"anything") {
		t.Error("the first 72 bytes do not log in")
	}
}

// Through Main with a real configuration: the subcommands, their operands
// and the database a server would use, opened without the lock.
func TestUser_ThroughMain(t *testing.T) {
	env, dir := testEnv(t)
	migrate(t, filepath.Join(dir, "klog.sqlite"))
	runIn := func(stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := Main(context.Background(), args, IO{In: strings.NewReader(stdin), Out: &out, Err: &errOut, Env: env})
		return code, out.String(), errOut.String()
	}
	code, out, errOut := runIn(answers("Ana", "ana@example.com", "secret123", "secret123", "admin"), "user", "create")
	wantRun(t, code, out, errOut, 0, "User ana@example.com created.")

	code, out, errOut = runIn("", "user", "change-role", "ana@example.com", "member")
	wantRun(t, code, out, errOut, 1, "At least one admin must remain.")
	if out != "At least one admin must remain.\n" || errOut != "" {
		t.Errorf("the refusal is printed as it is, alone on stdout: %q, stderr %q", out, errOut)
	}

	for _, args := range [][]string{{"user"}, {"user", "delete"}, {"user", "create", "extra"},
		{"user", "change-role", "ana@example.com"}, {"user", "reset-password", "x"}} {
		if code, _, errOut := runIn("", args...); code != 2 || !strings.Contains(errOut, "usage:") {
			t.Errorf("%v: exit %d, %q", args, code, errOut)
		}
	}

	env2, _ := testEnv(t)
	var errOut2 bytes.Buffer
	if code := Main(context.Background(), []string{"user", "change-role", "a@b.c", "admin"},
		IO{In: strings.NewReader(""), Out: &bytes.Buffer{}, Err: &errOut2, Env: env2}); code != 1 || !strings.Contains(errOut2.String(), "klog user:") {
		t.Errorf("no database: exit %d, %q", code, errOut2.String())
	}
}

// The end of the input as PHP reads it (checked against artisan with piped
// stdin): a question that finds nothing at all is "Aborted.", a password
// question is an empty answer instead, every question after that is empty
// too, and the role question takes its default unless a value was refused
// before, whose refusal then ends the command.
func TestUserCreate_EndOfInputAsPHPReadsIt(t *testing.T) {
	a := testkit.New(t)

	// The role question at the end: the default, member.
	code, out, errOut := userRun(t, a, answers("Jane", "j1@example.com", "secret123", "secret123"), "create")
	wantRun(t, code, out, errOut, 0, "User j1@example.com created.")
	if u, _ := userByEmail(t, a, "j1@example.com"); u.Role != store.RoleMember {
		t.Errorf("role %q", u.Role)
	}
	// A last line without its newline is still an answer.
	code, out, errOut = userRun(t, a, "Jane\nj2@example.com\nsecret123\nsecret123\nadmin", "create")
	wantRun(t, code, out, errOut, 0, "User j2@example.com created.")
	if u, _ := userByEmail(t, a, "j2@example.com"); u.Role != store.RoleAdmin {
		t.Errorf("role %q", u.Role)
	}
	// Refused values, then the end: the last refusal, not "Aborted.".
	code, out, errOut = userRun(t, a, answers("Jane", "j3@example.com", "secret123", "secret123", "x", "y"), "create")
	wantThrown(t, code, out, errOut, `Value "y" is invalid`)
	// A refused value on an unterminated last line: the read that follows
	// finds the input ended, an empty answer, so the default.
	code, out, errOut = userRun(t, a, "Jane\nj4@example.com\nsecret123\nsecret123\nx", "create")
	wantRun(t, code, out, errOut, 0, "User j4@example.com created.")
	// The confirmation at the end is empty: the passwords differ.
	code, out, errOut = userRun(t, a, answers("Jane", "j5@example.com", "secret123"), "create")
	wantRun(t, code, out, errOut, 1, "Passwords do not match.")
	// Both passwords at the end: empty, so they match, the role takes its
	// default and the insert fails on the null password.
	code, out, errOut = userRun(t, a, answers("Jane", "j6@example.com"), "create")
	wantThrown(t, code, out, errOut, "NOT NULL constraint failed: users.password")
	// A name on an unterminated line ends the input: the email is empty.
	code, out, errOut = userRun(t, a, "Jane", "create")
	wantRun(t, code, out, errOut, 1, "The email field is required.")
	// Nothing at all for the name.
	code, out, errOut = userRun(t, a, "", "create")
	wantThrown(t, code, out, errOut, "Aborted.")

	for _, email := range []string{"j3@example.com", "j5@example.com", "j6@example.com"} {
		if _, ok := userByEmail(t, a, email); ok {
			t.Errorf("%s was created", email)
		}
	}
}

// What PHP throws while creating, in its order: the hashed cast before the
// NOT NULL of the insert, name before password; printed on stdout.
func TestUserCreate_ThrownInPHPsOrder(t *testing.T) {
	a := testkit.New(t)
	code, out, errOut := userRun(t, a, answers("", "j1@example.com", "a\x00b", "a\x00b", ""), "create")
	wantThrown(t, code, out, errOut, "Bcrypt hashing not supported.")
	code, out, errOut = userRun(t, a, answers("", "j1@example.com", "", "", ""), "create")
	wantThrown(t, code, out, errOut, "NOT NULL constraint failed: users.name")
	costly := "$2y$31$" + strings.Repeat("a", 53)
	code, out, errOut = userRun(t, a, answers("Jane", "j1@example.com", costly, costly, ""), "create")
	wantThrown(t, code, out, errOut, "Could not verify the hashed value's configuration.")
	if _, ok := userByEmail(t, a, "j1@example.com"); ok {
		t.Error("a refused create wrote the user")
	}

	u := a.CreateUser(t, "jane@example.com", store.RoleMember, testkit.Password("original"))
	code, out, errOut = userRun(t, a, answers("jane@example.com"), "reset-password")
	wantThrown(t, code, out, errOut, "NOT NULL constraint failed: users.password")
	if got := a.User(t, u.ID); got.SessionEpoch != 0 || !a.Auth().CheckPassword(context.Background(), got, "original") {
		t.Errorf("the failed reset wrote the row: %+v", got)
	}
}

// A cancelled context (SIGINT) ends a prompt that is still waiting.
func TestPrompter_CancelEndsTheRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	r, w := io.Pipe()
	defer w.Close()
	p := newPrompter(ctx, IO{In: r, Out: &bytes.Buffer{}, Err: &bytes.Buffer{}})
	done := make(chan error, 1)
	go func() {
		_, err := p.ask("Name")
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt kept waiting after the cancel")
	}
}

// TestUserCommands_MessagesGoThroughTheFormatter: $this->info and
// $this->error print through Symfony's formatter, so a style tag in an
// email typed on the command line is read as markup, and an unknown colour
// ends the command with the formatter's exception, as in PHP.
func TestUserCommands_MessagesGoThroughTheFormatter(t *testing.T) {
	a := testkit.New(t)
	a.CreateUser(t, "jane@example.com", store.RoleAdmin)
	code, out, errOut := userRun(t, a, "", "change-role", "<fg=red>nobody@example.com</>", "admin")
	wantRun(t, code, out, errOut, 1, "No user found with email nobody@example.com.")
	code, out, errOut = userRun(t, a, "", "change-role", "<fg=nope>x@example.com", "admin")
	wantRun(t, code, out, errOut, 1, `Invalid "nope" color; expected one of (black, red, green, yellow, blue, magenta, cyan, white, default, gray, bright-red, bright-green, bright-yellow, bright-blue, bright-magenta, bright-cyan, bright-white).`)
	code, out, errOut = userRun(t, a, "", "change-role", "jane@example.com", "<info>wizard")
	wantRun(t, code, out, errOut, 1, "Invalid role 'wizard'. Valid roles: admin, member.")
	code, out, errOut = userRun(t, a, answers("Max", "max@example.com", "secret123", "secret123", ""), "create")
	wantRun(t, code, out, errOut, 0, "User max@example.com created.")
}

func TestSettingsHardening_EndsAPendingInviteWhenThePasswordIsResetByHand(t *testing.T) {
	a := testkit.New(t)
	ctx := context.Background()
	inv, err := a.Auth().Invite(ctx, auth.NewInvite{Name: "N", Email: "n@example.com", Role: store.RoleMember},
		func(token string) string { return "http://klog.test/invites/" + token })
	if err != nil {
		t.Fatal(err)
	}
	a.Sensitive(inv.Token)
	code, out, errOut := userRun(t, a, answers("n@example.com", "new-password", "new-password"), "reset-password")
	wantRun(t, code, out, errOut, 0, "Password updated for n@example.com.")
	if _, ok, err := store.InviteByUser(ctx, a.Store.Read(), inv.UserID); err != nil || ok {
		t.Errorf("the invite is still pending (%v, %v)", ok, err)
	}
	// Three days on, the purge leaves the user alone.
	a.Clock().Advance(72 * time.Hour)
	if _, err := a.Auth().PurgeExpiredInvites(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := userByEmail(t, a, "n@example.com"); !ok {
		t.Error("the purge deleted the user whose password was set")
	}
}
