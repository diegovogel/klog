package auth_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// loginRecorder is the Hasher LoginTimingTest swaps in: it records each
// comparison ("check", with the hash it used) and each new hash ("make", with
// its cost and the value hashed), and runs the real bcrypt. onCompare, when
// set, runs after each comparison (a revocation racing the login); tick,
// when set, runs inside each operation (the test clock moving while bcrypt
// works).
type loginRecorder struct {
	mu        sync.Mutex
	steps     []string
	hashes    []string
	costs     []int
	made      []string
	onCompare func()
	tick      func()
}

func (r *loginRecorder) Hash(pw []byte, cost int) (string, error) {
	r.mu.Lock()
	r.steps, r.costs, r.made = append(r.steps, "make"), append(r.costs, cost), append(r.made, string(pw))
	tick := r.tick
	r.mu.Unlock()
	if tick != nil {
		tick()
	}
	return auth.Bcrypt{}.Hash(pw, cost)
}

func (r *loginRecorder) Compare(hash string, pw []byte) bool {
	r.mu.Lock()
	r.steps, r.hashes = append(r.steps, "check"), append(r.hashes, hash)
	hook, tick := r.onCompare, r.tick
	r.mu.Unlock()
	if tick != nil {
		tick()
	}
	ok := auth.Bcrypt{}.Compare(hash, pw)
	if hook != nil {
		hook()
	}
	return ok
}

func (r *loginRecorder) Cost(hash string) (int, bool) { return auth.Bcrypt{}.Cost(hash) }

func (r *loginRecorder) Steps() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.steps)
}

// loginTry is one POST /login through the service, from a fresh guest
// session at the test client's address.
func loginTry(t *testing.T, a *testkit.App, email, password string) (*loginOutcome, error) {
	t.Helper()
	sess := guestSession(t, a)
	res, err := a.Auth().Login(context.Background(), sess, auth.LoginInput{Email: email, Password: password, IP: "192.0.2.1"})
	return &loginOutcome{UserID: sess.UserID, AuthEpoch: sess.AuthEpoch, Result: res}, err
}

type loginOutcome struct {
	UserID, AuthEpoch int64
	Result            auth.LoginResult
}

// loginWantFailed: the attempt was refused with auth.failed, nobody signed
// in, and the timebox was waited out (the test clock does not move).
func loginWantFailed(t *testing.T, a *testkit.App, got *loginOutcome, err error) {
	t.Helper()
	if !errors.Is(err, auth.ErrFailed) || err.Error() != "These credentials do not match our records." {
		t.Fatalf("err = %v, want auth.failed", err)
	}
	if got.UserID != 0 {
		t.Errorf("signed in as %d", got.UserID)
	}
	if calls := a.Sleeps().Calls(); len(calls) == 0 || calls[len(calls)-1] != 200*time.Millisecond {
		t.Errorf("the failure did not wait out the 200 ms timebox: %v", calls)
	}
}

func TestLoginTiming_LoginTiming_ComparesOnePasswordHashInsideTheTimeboxForEveryKnownEmail(t *testing.T) {
	for name, c := range map[string]struct {
		deactivated bool
		password    string
	}{
		"a deactivated user with the right password": {true, "secret123"},
		"a deactivated user with a wrong password":   {true, "wrong-password"},
		"a wrong password":                           {false, "wrong-password"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &loginRecorder{}
			a, _ := setup(t, testkit.WithHasher(rec))
			opts := []testkit.UserOption{testkit.Password("secret123")}
			if c.deactivated {
				opts = append(opts, testkit.Deactivated())
			}
			u := a.CreateUser(t, "ana@example.test", store.RoleMember, opts...)
			got, err := loginTry(t, a, u.Email, c.password)
			loginWantFailed(t, a, got, err)
			if steps := rec.Steps(); !slices.Equal(steps, []string{"check"}) {
				t.Errorf("steps %v, want one check", steps)
			}
		})
	}
}

func TestLoginTiming_LoginTiming_ComparesAgainstTheDummyHashForAnUnknownEmailWhenItMatchesTheHashingConfig(t *testing.T) {
	rec := &loginRecorder{}
	a, svc := setup(t, testkit.WithHasher(rec), testkit.WithBcryptCost(12))
	got, err := loginTry(t, a, "nobody@example.com", "secret123")
	loginWantFailed(t, a, got, err)
	if steps := rec.Steps(); !slices.Equal(steps, []string{"check"}) {
		t.Fatalf("steps %v, want one check", steps)
	}
	if rec.hashes[0] != auth.DummyHash || svc.NeedsRehash(rec.hashes[0]) {
		t.Errorf("compared against %q", rec.hashes[0])
	}
}

func TestLoginTiming_LoginTiming_HashesOnceAtTheConfiguredCostForAnUnknownEmailWhenTheDummyHashDoesNotMatchIt(t *testing.T) {
	rec := &loginRecorder{}
	a, svc := setup(t, testkit.WithHasher(rec))
	if !svc.NeedsRehash(auth.DummyHash) {
		t.Fatal("the dummy hash fits the test cost")
	}
	got, err := loginTry(t, a, "nobody@example.com", "secret123")
	loginWantFailed(t, a, got, err)
	// One operation, as for a known email: never a new hash plus a comparison.
	if steps := rec.Steps(); !slices.Equal(steps, []string{"make"}) || rec.costs[0] != a.BcryptCost() {
		t.Errorf("steps %v at costs %v, want one make at %d", steps, rec.costs, a.BcryptCost())
	}
}

// Go's Hash never refuses a long password (it cuts at 72 bytes, as
// password_hash does), so what PHP's BCRYPT_LIMIT would catch is checked
// directly: an unknown email hashes the fixed dummy value, never the
// submitted password.
func TestLoginTiming_LoginTiming_AnswersAnOverLongPasswordForAnUnknownEmailLikeOneForAKnownEmailUnderBCRYPTLIMIT(t *testing.T) {
	rec := &loginRecorder{}
	a, _ := setup(t, testkit.WithHasher(rec))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	tooLong := strings.Repeat("a", 100)
	before := len(rec.Steps())
	got, err := loginTry(t, a, "nobody@example.com", tooLong)
	loginWantFailed(t, a, got, err)
	rec.mu.Lock()
	steps, made := slices.Clone(rec.steps[before:]), slices.Clone(rec.made)
	rec.mu.Unlock()
	if !slices.Equal(steps, []string{"make"}) || made[len(made)-1] != "timing-safe-dummy-password" {
		t.Errorf("unknown email: steps %v, last hashed %q; want one make of the dummy value", steps, made[len(made)-1])
	}
	before = len(rec.Steps())
	got, err = loginTry(t, a, u.Email, tooLong)
	loginWantFailed(t, a, got, err)
	if steps := rec.Steps()[before:]; !slices.Equal(steps, []string{"check"}) {
		t.Errorf("known email: steps %v, want one check", steps)
	}
}

// Attempting, the hash and Failed all run inside the timebox: the bcrypt
// work of every failure path counts toward the 200 ms, so the wait after it
// is what is left. A success waits for nothing.
func TestLogin_TimeboxCoversTheHash(t *testing.T) {
	for name, c := range map[string]struct {
		email, password string
		deactivated     bool
		cost            int
	}{
		"unknown email, dummy hash compared": {"nobody@example.com", "secret123", false, 12},
		"unknown email, dummy value hashed":  {"nobody@example.com", "secret123", false, 0},
		"wrong password":                     {"ana@example.test", "wrong-password", false, 0},
		"deactivated, right password":        {"ana@example.test", "secret123", true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &loginRecorder{}
			opts := []testkit.Option{testkit.WithHasher(rec)}
			if c.cost != 0 {
				opts = append(opts, testkit.WithBcryptCost(c.cost))
			}
			a, _ := setup(t, opts...)
			uopts := []testkit.UserOption{testkit.Password("secret123")}
			if c.deactivated {
				uopts = append(uopts, testkit.Deactivated())
			}
			if c.cost == 0 {
				a.CreateUser(t, "ana@example.test", store.RoleMember, uopts...)
			}
			rec.tick = func() { a.Clock().Advance(70 * time.Millisecond) }
			_, err := loginTry(t, a, c.email, c.password)
			if !errors.Is(err, auth.ErrFailed) {
				t.Fatalf("err = %v", err)
			}
			if calls := a.Sleeps().Calls(); len(calls) != 1 || calls[0] != 130*time.Millisecond {
				t.Errorf("waited %v, want 130ms: the hash did not run inside the timebox", calls)
			}
		})
	}
}

func TestLoginTiming_LoginTiming_LogsInAnActiveUserWithTheRightPasswordAfterOneComparison(t *testing.T) {
	rec := &loginRecorder{}
	a, _ := setup(t, testkit.WithHasher(rec))
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.Password("secret123"))
	got, err := loginTry(t, a, u.Email, "secret123")
	if err != nil {
		t.Fatal(err)
	}
	if steps := rec.Steps(); !slices.Equal(steps, []string{"check"}) {
		t.Errorf("steps %v, want one check", steps)
	}
	if got.UserID != u.ID {
		t.Errorf("signed in as %d, want %d", got.UserID, u.ID)
	}
	// The timebox returns early on success.
	if calls := a.Sleeps().Calls(); len(calls) != 0 {
		t.Errorf("a successful login waited %v", calls)
	}
}

func TestLoginTiming_LoginTiming_StillRehashesAnOutdatedPasswordHashOnLogin(t *testing.T) {
	a, svc := setup(t)
	outdated, err := auth.Bcrypt{}.Hash([]byte("secret123"), 5)
	if err != nil {
		t.Fatal(err)
	}
	u := a.CreateUser(t, "ana@example.test", store.RoleMember, testkit.PasswordHash(outdated))
	if _, err := loginTry(t, a, u.Email, "secret123"); err != nil {
		t.Fatal(err)
	}
	stored := a.User(t, u.ID)
	if cost, _ := (auth.Bcrypt{}).Cost(stored.Password); cost != a.BcryptCost() || svc.NeedsRehash(stored.Password) {
		t.Errorf("stored hash %q has cost %d, want %d", stored.Password, cost, a.BcryptCost())
	}
	if !svc.CheckPassword(stored, "secret123") {
		t.Error("the rehashed password does not verify")
	}
}

func TestLoginTiming_LoginTiming_ThrottlesUnknownEmailsLikeKnownOnes(t *testing.T) {
	a, _ := setup(t)
	for range 5 {
		got, err := loginTry(t, a, "nobody@example.com", "secret123")
		loginWantFailed(t, a, got, err)
	}
	_, err := loginTry(t, a, "nobody@example.com", "secret123")
	var throttled *auth.ThrottledError
	if !errors.As(err, &throttled) || !strings.Contains(err.Error(), "Too many login attempts") {
		t.Fatalf("err = %v, want the throttle", err)
	}
}
