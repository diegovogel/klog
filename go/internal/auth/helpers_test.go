package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/testkit"
)

// The helpers the login, two-factor and invite tests share, over a whole
// testkit app (bcrypt cost 4, mail to a.Mail(), timebox waits to
// a.Sleeps()). A helper one of those files adds for itself is prefixed with
// its area (login, tfa, invite); the auth core's own tests use the "core"
// helpers in users_test.go.

// setup is a testkit app and its auth service.
func setup(t *testing.T, opts ...testkit.Option) (*testkit.App, *auth.Service) {
	t.Helper()
	a := testkit.New(t, opts...)
	return a, a.Auth()
}

// guestSession is the fresh, unsaved session a request without a cookie
// loads.
func guestSession(t *testing.T, a *testkit.App) *session.Session {
	t.Helper()
	sess, err := a.Sessions().Load(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

// signIn starts a session signed in as u at the epoch of the users row as
// stored now, as a login's Write does.
func signIn(t *testing.T, a *testkit.App, u store.User) *session.Session {
	t.Helper()
	sess := guestSession(t, a)
	row := a.User(t, u.ID)
	write(t, a, func(tx *store.Tx) error { return a.Sessions().Login(tx, sess, row.ID, row.SessionEpoch) })
	return sess
}

// reload loads sess again from its cookie, as its next request would; ok
// is false when its row is gone (the request gets a fresh session).
func reload(t *testing.T, a *testkit.App, sess *session.Session) (*session.Session, bool) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: session.CookieName, Value: sess.ID()})
	got, err := a.Sessions().Load(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return got, got.ID() == sess.ID()
}

// write runs fn in one Write and fails the test on an error.
func write(t *testing.T, a *testkit.App, fn func(tx *store.Tx) error) {
	t.Helper()
	if err := a.Store.Write(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

// holdWriter takes the single writer in another goroutine until the
// returned release is called.
func holdWriter(t *testing.T, a *testkit.App) (release func()) {
	t.Helper()
	held, done, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		_ = a.Store.Write(context.Background(), func(*store.Tx) error {
			close(held)
			<-done
			return nil
		})
	}()
	<-held
	var once sync.Once
	return func() { once.Do(func() { close(done); <-finished }) }
}

// revoke is User::revokeSessions with r, keeping nothing: the way a test
// reaches epoch N is N revocations, as the PHP tests do.
func revoke(t *testing.T, a *testkit.App, userID int64, r auth.Revocation) int64 {
	t.Helper()
	var epoch int64
	write(t, a, func(tx *store.Tx) (err error) {
		epoch, err = a.Auth().Revoke(tx.Context(), tx, userID, r, auth.Keep{})
		return err
	})
	return epoch
}

// sessionRows counts the user's sessions rows.
func sessionRows(t *testing.T, a *testkit.App, userID int64) int {
	t.Helper()
	var n int
	if err := a.Store.Read().QueryRowContext(context.Background(), `SELECT count(*) FROM sessions WHERE user_id = ?`, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// deviceHashes lists the token hashes of the user's remembered devices.
func deviceHashes(t *testing.T, a *testkit.App, userID int64) []string {
	t.Helper()
	rows, err := a.Store.Read().QueryContext(context.Background(),
		`SELECT token_hash FROM two_factor_remembered_devices WHERE user_id = ? ORDER BY token_hash`, userID)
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
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// kv reads a live kv entry (cache keys: an email code, a limiter counter).
func kv(t *testing.T, a *testkit.App, key string) (string, bool) {
	t.Helper()
	v, ok, err := store.GetKV(context.Background(), a.Store.Read(), key, a.Clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// TestHelpers_SignInReloadRevoke: the shared helpers behave as the tests
// built on them assume.
func TestHelpers_SignInReloadRevoke(t *testing.T) {
	a, svc := setup(t)
	u := a.CreateUser(t, "u@example.test", store.RoleMember)
	sess := signIn(t, a, u)
	if got, ok := reload(t, a, sess); !ok || got.UserID != u.ID || sessionRows(t, a, u.ID) != 1 {
		t.Fatalf("reloaded %+v, %v", got, ok)
	}
	if epoch := revoke(t, a, u.ID, auth.Revocation{DeleteDevices: true}); epoch != 1 {
		t.Fatalf("epoch %d", epoch)
	}
	got, _ := reload(t, a, sess)
	if !auth.Stale(got, a.User(t, u.ID)) {
		t.Error("a session from before the revocation is not stale")
	}
	if len(deviceHashes(t, a, u.ID)) != 0 {
		t.Error("devices left")
	}
	if _, ok := kv(t, a, "absent"); ok {
		t.Error("an absent kv key was found")
	}
	if svc != a.Auth() {
		t.Error("setup returned another service")
	}
}
