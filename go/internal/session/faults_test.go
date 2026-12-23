package session_test

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
	"github.com/diegovogel/klog/internal/testkit"
)

// Every database call of every session change, failed in turn: the change
// reports it, the stored rows stay as they were, the request's session keeps
// the ID its cookie has (so the response never names a row that is not
// there), and no cookie is set.
func TestSession_AFailedCallLeavesTheSessionAsItWas(t *testing.T) {
	ctx := context.Background()
	for name, run := range map[string]func(db *store.DB, st *session.Store, s *session.Session, w *httptest.ResponseRecorder) error{
		"commit": func(_ *store.DB, st *session.Store, s *session.Session, w *httptest.ResponseRecorder) error {
			return st.Commit(ctx, w, s, false)
		},
		// A session this request made is inserted, not updated.
		"commit a new session": func(_ *store.DB, st *session.Store, s *session.Session, w *httptest.ResponseRecorder) error {
			fresh, err := st.Load(ctx, httptest.NewRequest(http.MethodGet, "/", nil))
			if err != nil {
				return err
			}
			// The signed-in session of the case stays as it is either way.
			return st.Commit(ctx, w, fresh, false)
		},
		"login": func(db *store.DB, st *session.Store, s *session.Session, _ *httptest.ResponseRecorder) error {
			return db.Write(ctx, func(tx *store.Tx) error { return st.Login(tx, s, 1, 2) })
		},
		"migrate": func(db *store.DB, st *session.Store, s *session.Session, _ *httptest.ResponseRecorder) error {
			return db.Write(ctx, func(tx *store.Tx) error { return st.Migrate(tx, s) })
		},
		"move the epoch": func(db *store.DB, st *session.Store, s *session.Session, _ *httptest.ResponseRecorder) error {
			return db.Write(ctx, func(tx *store.Tx) error { return st.MoveEpoch(tx, s, 2) })
		},
		// A session no longer at the epoch before: the second read, which
		// tells a row that is gone from one that moved, can fail too.
		"move a stale epoch": func(db *store.DB, st *session.Store, s *session.Session, _ *httptest.ResponseRecorder) error {
			err := db.Write(ctx, func(tx *store.Tx) error { return st.MoveEpoch(tx, s, 9) })
			if err == session.ErrEpochMoved {
				return nil
			}
			return err
		},
		"invalidate": func(_ *store.DB, st *session.Store, s *session.Session, _ *httptest.ResponseRecorder) error {
			return st.Invalidate(ctx, s)
		},
	} {
		t.Run(name, func(t *testing.T) {
			faults := &storetest.Faults{}
			db := testkit.New(t, testkit.WithDriver(faults.Driver())).Store
			seedUser(t, db, 1)
			c := &clock{t: start}
			st := session.NewStore(db, session.Options{Lifetime: lifetime, Now: c.Now, Rand: rand.NewChaCha8([32]byte{4})})
			f := &fixture{t: t, db: db, clock: c, st: st}
			for n := 1; ; n++ {
				if n > 20 {
					t.Fatal("the change never ran through")
				}
				// A fresh signed-in session, loaded as a request loads it.
				first, _ := f.request("", false, nil)
				if err := db.Write(ctx, func(tx *store.Tx) error { return st.Login(tx, first, 1, 1) }); err != nil {
					t.Fatal(err)
				}
				s, err := st.Load(ctx, cookieRequest(first.ID()))
				if err != nil {
					t.Fatal(err)
				}
				before, id := rows(t, db), s.ID()
				w := httptest.NewRecorder()
				faults.FailCall(n)
				err = run(db, st, s, w)
				if !faults.Disarm() {
					if err != nil {
						t.Fatalf("with no failure: %v", err)
					}
					return
				}
				if err == nil {
					t.Errorf("call %d failed and the change reported success", n)
				}
				if s.ID() != id || len((&http.Response{Header: w.Header()}).Cookies()) != 0 {
					t.Errorf("call %d failed: the session moved or a cookie was set", n)
				}
				if after := rows(t, db); after != before {
					t.Errorf("call %d failed and a row changed:\nbefore %s\nafter  %s", n, before, after)
				}
			}
		})
	}

	// The load itself: a failed read is an error, never a fresh guest
	// session that would replace the cookie.
	faults := &storetest.Faults{}
	db := testkit.New(t, testkit.WithDriver(faults.Driver())).Store
	st := session.NewStore(db, session.Options{Lifetime: lifetime, Now: (&clock{t: start}).Now, Rand: rand.NewChaCha8([32]byte{4})})
	faults.FailCall(1)
	s, err := st.Load(ctx, cookieRequest("some-id"))
	if !faults.Disarm() || err == nil || s != nil {
		t.Errorf("Load: session %v, error %v", s, err)
	}

	// No randomness for the new ID: the old one stays.
	seedUser(t, db, 1)
	r := &failingReader{n: 1 << 20}
	st = session.NewStore(db, session.Options{Lifetime: lifetime, Now: (&clock{t: start}).Now, Rand: r})
	s, err = st.Load(ctx, httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx *store.Tx) error { return st.Login(tx, s, 1, 1) }); err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	r.n = 0
	if err := db.Write(ctx, func(tx *store.Tx) error { return st.Migrate(tx, s) }); err == nil || s.ID() != id {
		t.Errorf("Migrate without randomness: %v, id moved %v", err, s.ID() != id)
	}
}

// rows is the sessions table as text.
func rows(t *testing.T, db *store.DB) string {
	t.Helper()
	var out string
	q := `SELECT COALESCE(group_concat(hex(id_hash) || ' ' || COALESCE(user_id, '-') || ' ' || auth_epoch || ' ' ||
two_factor_ok || ' ' || csrf_token || ' ' || data, char(10)), '') FROM (SELECT * FROM sessions ORDER BY id_hash)`
	if err := db.Read().QueryRowContext(context.Background(), q).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}
