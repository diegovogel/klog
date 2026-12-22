package auth_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

// The helpers of this slice's tests are prefixed "core", so the other
// files of this package never declare the same name.

var coreStart = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// coreClock is a settable clock.
type coreClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *coreClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *coreClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type coreEnv struct {
	svc      *auth.Service
	db       *store.DB
	sessions *session.Store
	clock    *coreClock
	opts     auth.Options
}

// coreKey is a random app secret.
func coreKey(t testing.TB) secret.Key {
	t.Helper()
	raw := make([]byte, secret.KeySize)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	k, err := secret.ParseKey(secret.New(base64.StdEncoding.EncodeToString(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// coreSetup builds a Service at bcrypt cost 4 over a fresh database.
func coreSetup(t *testing.T, edit ...func(*auth.Options)) *coreEnv {
	t.Helper()
	db := storetest.Open(t, sqlite.Default)
	clock := &coreClock{t: coreStart}
	key := coreKey(t)
	box, err := secret.NewBox(rand.Reader, key)
	if err != nil {
		t.Fatal(err)
	}
	sessions := session.NewStore(db, session.Options{Lifetime: 2 * time.Hour, Now: clock.Now, Rand: rand.Reader})
	o := auth.Options{
		DB: db, Sessions: sessions, Now: clock.Now, Rand: rand.Reader, Cost: 4, Box: box,
		RememberKeys: [][]byte{key.Subkey(secret.LabelRemember)}, EmailCodeKey: key.Subkey(secret.LabelEmailCode),
	}
	for _, e := range edit {
		e(&o)
	}
	return &coreEnv{svc: auth.New(o), db: db, sessions: sessions, clock: clock, opts: o}
}

// coreUser creates a user whose password is "password".
func coreUser(t *testing.T, e *coreEnv, email string, role store.UserRole) store.User {
	t.Helper()
	u, err := e.svc.CreateUser(context.Background(), auth.NewUser{Name: "User " + email, Email: email, Password: "password", Role: role})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func coreRead(t *testing.T, e *coreEnv, id int64) store.User {
	t.Helper()
	u, ok, err := store.UserByID(context.Background(), e.db.Read(), id)
	if err != nil || !ok {
		t.Fatalf("user %d: %v, %v", id, ok, err)
	}
	return u
}

func coreWrite(t *testing.T, e *coreEnv, fn func(tx *store.Tx) error) {
	t.Helper()
	if err := e.db.Write(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

// coreSignIn starts a session and signs u in at the epoch of the row as
// read now, as a login does.
func coreSignIn(t *testing.T, e *coreEnv, u store.User) *session.Session {
	t.Helper()
	sess, err := e.sessions.Load(context.Background(), httptest.NewRequest("GET", "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	row := coreRead(t, e, u.ID)
	coreWrite(t, e, func(tx *store.Tx) error { return e.sessions.Login(tx, sess, row.ID, row.SessionEpoch) })
	return sess
}

// coreReload loads sess again from its cookie, as its next request would;
// ok is false when the row is gone.
func coreReload(t *testing.T, e *coreEnv, sess *session.Session) (*session.Session, bool) {
	t.Helper()
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: sess.ID()})
	got, err := e.sessions.Load(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return got, got.ID() == sess.ID()
}

func coreSessionRows(t *testing.T, e *coreEnv, userID int64) int {
	t.Helper()
	var n int
	if err := e.db.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM sessions WHERE user_id = ?`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func coreDevices(t *testing.T, e *coreEnv, userID int64) []string {
	t.Helper()
	rows, err := e.db.Read().QueryContext(context.Background(), `SELECT token_hash FROM two_factor_remembered_devices WHERE user_id = ? ORDER BY token_hash`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	return out
}

func coreAddDevice(t *testing.T, e *coreEnv, userID int64, hash string) {
	t.Helper()
	coreWrite(t, e, func(tx *store.Tx) error {
		return store.InsertDevice(tx.Context(), tx, userID, hash, e.clock.Now().Add(24*time.Hour), e.clock.Now())
	})
}

func TestDeactivateCyclesRememberToken_CyclesTheRememberTokenOnDeactivateKillingLegacyRememberMeCookies(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	coreWrite(t, e, func(tx *store.Tx) error { return store.CycleRememberToken(tx.Context(), tx, u.ID, "old-recaller") })
	cookie := e.svc.RememberValue(coreRead(t, e, u.ID))

	if err := e.svc.Deactivate(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	fresh := coreRead(t, e, u.ID)
	if fresh.RememberToken.V == "old-recaller" || len(fresh.RememberToken.V) != 60 {
		t.Fatalf("remember_token after deactivate = %q", fresh.RememberToken.V)
	}
	_, mac, _ := e.svc.ParseRemember(cookie)
	if ok, _ := e.svc.RememberMatches(fresh, mac); ok {
		t.Fatal("a remember cookie from before the deactivation still matches")
	}
}

func TestDeactivationEnforcement_ClearsDatabaseSessionsForTheDeactivatedUserWhenUsingTheDatabaseSessionDriver(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	other := coreUser(t, e, "b@example.com", store.RoleMember)
	keep := coreSignIn(t, e, other)
	coreSignIn(t, e, u)
	coreSignIn(t, e, u)

	if err := e.svc.Deactivate(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	if n := coreSessionRows(t, e, u.ID); n != 0 {
		t.Fatalf("the deactivated user still has %d sessions", n)
	}
	if _, ok := coreReload(t, e, keep); !ok {
		t.Fatal("another user's session was deleted")
	}
}

func TestDeactivate_RevokesEverything(t *testing.T) {
	e := coreSetup(t)
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	coreAddDevice(t, e, u.ID, "device")
	e.clock.Advance(time.Minute)
	if err := e.svc.Deactivate(context.Background(), u.ID); err != nil {
		t.Fatal(err)
	}
	got := coreRead(t, e, u.ID)
	stamp := store.NewText(store.FormatTime(e.clock.Now()))
	if got.DeactivatedAt != stamp || got.SessionEpoch != 1 || got.SessionInvalidatedAt != stamp || got.UpdatedAt != stamp ||
		got.Password != u.Password {
		t.Fatalf("deactivated row: %+v", got)
	}
	if d := coreDevices(t, e, u.ID); len(d) != 0 {
		t.Fatalf("remembered devices left: %v", d)
	}
	if err := e.svc.Deactivate(context.Background(), 999); !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestDeactivate_LastActiveAdminRefused(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	admin := coreUser(t, e, "admin@example.com", store.RoleAdmin)
	if err := e.svc.Deactivate(ctx, admin.ID); !errors.Is(err, auth.ErrLastActiveAdmin) {
		t.Fatalf("deactivating the only admin: %v", err)
	}
	if got := coreRead(t, e, admin.ID); got != admin {
		t.Fatalf("a refused deactivation wrote: %+v", got)
	}
	second := coreUser(t, e, "second@example.com", store.RoleAdmin)
	if err := e.svc.Deactivate(ctx, admin.ID); err != nil {
		t.Fatalf("deactivating one of two admins: %v", err)
	}
	if err := e.svc.Deactivate(ctx, second.ID); !errors.Is(err, auth.ErrLastActiveAdmin) {
		t.Fatalf("a deactivated admin still counted: %v", err)
	}
	// An already deactivated admin is not the guard's concern.
	if err := e.svc.Deactivate(ctx, admin.ID); err != nil {
		t.Fatalf("deactivating a deactivated admin again: %v", err)
	}
	if got := coreRead(t, e, admin.ID); got.SessionEpoch != 2 {
		t.Fatalf("epoch after a second deactivation = %d, want 2 (revokeSessions runs again)", got.SessionEpoch)
	}
}

func TestChangeRole_LastAdminGuard(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	admin := coreUser(t, e, "admin@example.com", store.RoleAdmin)
	member := coreUser(t, e, "member@example.com", store.RoleMember)

	if changed, err := e.svc.ChangeRole(ctx, admin.ID, store.RoleMember); !errors.Is(err, auth.ErrLastAdmin) || changed {
		t.Fatalf("demoting the last admin: %v, %v", changed, err)
	}
	e.clock.Advance(time.Minute)
	if changed, err := e.svc.ChangeRole(ctx, admin.ID, store.RoleAdmin); err != nil || changed {
		t.Fatalf("same role: %v, %v", changed, err)
	}
	if got := coreRead(t, e, admin.ID); got != admin {
		t.Fatalf("a same-role change wrote: %+v", got)
	}
	if changed, err := e.svc.ChangeRole(ctx, member.ID, store.RoleAdmin); err != nil || !changed {
		t.Fatalf("promoting: %v, %v", changed, err)
	}
	if got := coreRead(t, e, member.ID); got.Role != store.RoleAdmin || got.UpdatedAt.V != store.FormatTime(e.clock.Now()) {
		t.Fatalf("promoted: %+v", got)
	}
	if changed, err := e.svc.ChangeRole(ctx, admin.ID, store.RoleMember); err != nil || !changed {
		t.Fatalf("demoting one of two admins: %v, %v", changed, err)
	}
	if _, err := e.svc.ChangeRole(ctx, member.ID, "owner"); err == nil {
		t.Fatal("an unknown role was accepted")
	}
	if _, err := e.svc.ChangeRole(ctx, 999, store.RoleAdmin); !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

// TestChangeRole_ParallelDemotionsKeepOneAdmin: two admins demote each
// other at once; the guard counts inside the Write, so one is refused.
func TestChangeRole_ParallelDemotionsKeepOneAdmin(t *testing.T) {
	e := coreSetup(t)
	a := coreUser(t, e, "a@example.com", store.RoleAdmin)
	b := coreUser(t, e, "b@example.com", store.RoleAdmin)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, id := range []int64{a.ID, b.ID} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.svc.ChangeRole(context.Background(), id, store.RoleMember)
		}()
	}
	wg.Wait()
	refused := 0
	for _, err := range errs {
		if errors.Is(err, auth.ErrLastAdmin) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("refused %d of two parallel demotions, want 1", refused)
	}
}

func TestReactivate_KeepsTheEpoch(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	sess := coreSignIn(t, e, u)
	if err := e.svc.Deactivate(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	if err := e.svc.Reactivate(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	got := coreRead(t, e, u.ID)
	if got.DeactivatedAt.Valid || got.SessionEpoch != 1 || got.UpdatedAt.V != store.FormatTime(e.clock.Now()) {
		t.Fatalf("reactivated: %+v", got)
	}
	if !auth.Stale(sess, got) {
		t.Fatal("a session from before the deactivation lives again after the reactivation")
	}
	before := got
	e.clock.Advance(time.Minute)
	if err := e.svc.Reactivate(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if got := coreRead(t, e, u.ID); got != before {
		t.Fatalf("reactivating an active user wrote: %+v", got)
	}
	if err := e.svc.Reactivate(ctx, 999); !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestCreateUser_HashesThroughTheCast(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	u := coreUser(t, e, "a@example.com", "")
	if u.Role != store.RoleMember || !strings.HasPrefix(u.Password, "$2y$04$") || !e.svc.CheckPassword(context.Background(), u, "password") {
		t.Fatalf("created: %+v", u)
	}
	stamp := store.NewText(store.FormatTime(coreStart))
	if u.CreatedAt != stamp || u.UpdatedAt != stamp || u.EmailVerifiedAt.Valid {
		t.Fatalf("created timestamps: %+v", u)
	}

	// The write looks for the address, in any letter case (D124).
	var err error
	for _, email := range []string{"a@example.com", "A@Example.COM"} {
		if _, err = e.svc.CreateUser(ctx, auth.NewUser{Name: "x", Email: email, Password: "password"}); !errors.Is(err, auth.ErrEmailTaken) {
			t.Fatalf("a taken email: %v", err)
		}
	}

	// The hashed cast stores a value password_get_info calls bcrypt as it
	// is, when its cost is at most the configured one, and refuses a higher
	// cost.
	ready := "$2y$04$" + strings.Repeat("a", 53)
	if u, err := e.svc.CreateUser(ctx, auth.NewUser{Name: "x", Email: "b@example.com", Password: ready}); err != nil || u.Password != ready {
		t.Fatalf("a bcrypt-looking password: %v, %q", err, u.Password)
	}
	tooCostly := "$2y$10$" + strings.Repeat("a", 53)
	if _, err := e.svc.CreateUser(ctx, auth.NewUser{Name: "x", Email: "c@example.com", Password: tooCostly}); !errors.Is(err, auth.ErrHashConfig) {
		t.Fatalf("a bcrypt-looking password above the cost: %v", err)
	}

	_, err = e.svc.CreateUser(ctx, auth.NewUser{Name: "x", Email: "d@example.com", Password: "a\x00b"})
	if !errors.Is(err, auth.ErrNulByte) || err.Error() != "Bcrypt hashing not supported." {
		t.Fatalf("a NUL byte: %v", err)
	}
	if _, ok, _ := store.UserByEmail(ctx, e.db.Read(), "d@example.com"); ok {
		t.Fatal("a refused password created a user")
	}
}

// An empty name or password is PHP's null: the hashed cast (which skips a
// null password) comes first, then the INSERT's NOT NULL failure, name
// before password, and nothing is written.
func TestCreateUser_NullNameOrPasswordInPHPsOrder(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	for _, c := range []struct {
		name, password string
		want           error
	}{
		{"", "a\x00b", auth.ErrNulByte},
		{"", "$2y$10$" + strings.Repeat("a", 53), auth.ErrHashConfig},
		{"", "secret123", auth.NotNullError{Column: "name"}},
		{"", "", auth.NotNullError{Column: "name"}},
		{"x", "", auth.NotNullError{Column: "password"}},
	} {
		_, err := e.svc.CreateUser(ctx, auth.NewUser{Name: c.name, Email: "n@example.com", Password: c.password})
		if !errors.Is(err, c.want) {
			t.Errorf("name %q, password %q: %v, want %v", c.name, c.password, err, c.want)
		}
	}
	if _, ok, _ := store.UserByEmail(ctx, e.db.Read(), "n@example.com"); ok {
		t.Fatal("a refused create wrote a user")
	}
	if got := (auth.NotNullError{Column: "name"}).Error(); got != "NOT NULL constraint failed: users.name" {
		t.Errorf("message %q", got)
	}
}

func TestResetPassword_RevokesEveryDevice(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	u := coreUser(t, e, "a@example.com", store.RoleMember)
	coreWrite(t, e, func(tx *store.Tx) error { return store.CycleRememberToken(tx.Context(), tx, u.ID, "old-token") })
	cookie := e.svc.RememberValue(coreRead(t, e, u.ID))
	sess := coreSignIn(t, e, u)
	coreAddDevice(t, e, u.ID, "device")

	e.clock.Advance(time.Minute)
	if err := e.svc.ResetPassword(ctx, u.ID, "new-secret-1234"); err != nil {
		t.Fatal(err)
	}
	got := coreRead(t, e, u.ID)
	stamp := store.NewText(store.FormatTime(e.clock.Now()))
	if !e.svc.CheckPassword(context.Background(), got, "new-secret-1234") || e.svc.CheckPassword(context.Background(), got, "password") || got.SessionEpoch != 1 ||
		got.SessionInvalidatedAt != stamp || got.UpdatedAt != stamp || got.RememberToken.V == "old-token" || len(got.RememberToken.V) != 60 {
		t.Fatalf("after reset: %+v", got)
	}
	if d := coreDevices(t, e, u.ID); len(d) != 0 {
		t.Fatalf("devices left: %v", d)
	}
	reloaded, ok := coreReload(t, e, sess)
	if !ok || !auth.Stale(reloaded, got) {
		t.Fatal("a session from before the reset is not stale (its row stays, as PHP keeps it)")
	}
	_, mac, _ := e.svc.ParseRemember(cookie)
	if ok, _ := e.svc.RememberMatches(got, mac); ok {
		t.Fatal("a remember cookie from before the reset still matches")
	}
	if err := e.svc.ResetPassword(ctx, 999, "x"); !errors.Is(err, store.ErrNoUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

// A reset ends a pending invite (User::changePassword). An accepted one, and
// another user's, stay.
func TestResetPassword_EndsOnlyThePendingInvite(t *testing.T) {
	e := coreSetup(t)
	ctx := context.Background()
	invited := func(email, token string, accepted bool) store.User {
		u := coreUser(t, e, email, store.RoleMember)
		coreWrite(t, e, func(tx *store.Tx) error {
			now := e.clock.Now()
			inv, err := store.InsertInvite(tx.Context(), tx, u.ID, token, now.Add(time.Hour), now)
			if err != nil || !accepted {
				return err
			}
			_, err = store.ClaimInvite(tx.Context(), tx, inv.ID, now)
			return err
		})
		return u
	}
	pending := invited("pending@example.com", "a", false)
	accepted := invited("accepted@example.com", "b", true)
	other := invited("other@example.com", "c", false)
	for _, u := range []store.User{pending, accepted} {
		if err := e.svc.ResetPassword(ctx, u.ID, "new-secret-1234"); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		u    store.User
		want bool
	}{{pending, false}, {accepted, true}, {other, true}} {
		if _, ok, err := store.InviteByUser(ctx, e.db.Read(), c.u.ID); err != nil || ok != c.want {
			t.Errorf("%s: invite present %v (%v), want %v", c.u.Email, ok, err, c.want)
		}
	}
}
