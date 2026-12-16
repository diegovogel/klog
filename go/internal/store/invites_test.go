package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

func insertInvite(t *testing.T, db *store.DB, userID int64, token string, expires time.Time) store.UserInvite {
	t.Helper()
	var inv store.UserInvite
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
		inv, err = store.InsertInvite(ctx, tx, userID, token, expires, writeNow)
		return err
	})
	return inv
}

// sequences reads the sqlite_sequence rows of users and user_invites, -1
// for a table that has none.
func sequences(t *testing.T, db *store.DB) (users, invites int64) {
	t.Helper()
	read := func(name string) int64 {
		var seq int64 = -1
		rows, err := db.Read().QueryContext(context.Background(), `SELECT seq FROM sqlite_sequence WHERE name = ?`, name)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := rows.Scan(&seq); err != nil {
				t.Fatal(err)
			}
		}
		return seq
	}
	return read("users"), read("user_invites")
}

func TestStore_InviteRoundTrip(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	ctx := context.Background()
	u := insertUser(t, db, "a@example.com", "", writeNow)
	expires := writeNow.Add(48 * time.Hour)
	inv := insertInvite(t, db, u.ID, "tok", expires)
	want := store.UserInvite{ID: inv.ID, UserID: u.ID, Token: "tok", ExpiresAt: store.FormatTime(expires),
		CreatedAt: store.NewText(store.FormatTime(writeNow)), UpdatedAt: store.NewText(store.FormatTime(writeNow))}
	if inv != want || inv.ID == 0 {
		t.Fatalf("inserted %+v, want %+v", inv, want)
	}
	if got, ok, err := store.InviteByToken(ctx, db.Read(), "tok"); err != nil || !ok || got != want {
		t.Fatalf("by token: %+v, %v, %v", got, ok, err)
	}
	if got, ok, err := store.InviteByUser(ctx, db.Read(), u.ID); err != nil || !ok || got != want {
		t.Fatalf("by user: %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := store.InviteByToken(ctx, db.Read(), "TOK"); ok || err != nil {
		t.Fatalf("token lookup is not exact: %v, %v", ok, err)
	}

	later := writeNow.Add(time.Hour)
	for i, wantClaimed := range []bool{true, false} {
		var claimed bool
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
			claimed, err = store.ClaimInvite(ctx, tx, inv.ID, later.Add(time.Duration(i)*time.Minute))
			return err
		})
		if claimed != wantClaimed {
			t.Fatalf("claim %d = %v, want %v", i, claimed, wantClaimed)
		}
	}
	got, _, _ := store.InviteByToken(ctx, db.Read(), "tok")
	if stamp := store.NewText(store.FormatTime(later)); got.AcceptedAt != stamp || got.UpdatedAt != stamp {
		t.Fatalf("claimed invite: %+v", got)
	}

	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return store.DeleteInvite(ctx, tx, inv.ID) })
	if _, ok, err := store.InviteByUser(ctx, db.Read(), u.ID); ok || err != nil {
		t.Fatalf("deleted invite still there: %v, %v", ok, err)
	}
}

func TestStore_ExpiredInvites(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	past := insertInvite(t, db, insertUser(t, db, "past@example.com", "", writeNow).ID, "past", writeNow.Add(-time.Second))
	insertInvite(t, db, insertUser(t, db, "now@example.com", "", writeNow).ID, "now", writeNow)
	insertInvite(t, db, insertUser(t, db, "future@example.com", "", writeNow).ID, "future", writeNow.Add(time.Hour))
	accepted := insertInvite(t, db, insertUser(t, db, "accepted@example.com", "", writeNow).ID, "accepted", writeNow.Add(-time.Hour))
	writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
		_, err := store.ClaimInvite(ctx, tx, accepted.ID, writeNow)
		return err
	})
	got, err := store.ExpiredInvites(context.Background(), db.Read(), writeNow)
	if err != nil || len(got) != 1 || got[0].ID != past.ID {
		t.Fatalf("expired = %+v, %v; want only the one before now", got, err)
	}
}

func TestStore_UndoInviteOnlyWhileUnchanged(t *testing.T) {
	// inviteGone: no invite has the token "tok" any more (a resend
	// replaced it, or the undo deleted it).
	type state struct{ userGone, inviteGone, undone bool }
	cases := []struct {
		name   string
		change func(ctx context.Context, tx *store.Tx, u store.User, inv store.UserInvite) error
		want   state
	}{
		{"unchanged", nil, state{userGone: true, inviteGone: true, undone: true}},
		{"resent meanwhile", func(ctx context.Context, tx *store.Tx, u store.User, inv store.UserInvite) error {
			if err := store.DeleteInvite(ctx, tx, inv.ID); err != nil {
				return err
			}
			_, err := store.InsertInvite(ctx, tx, u.ID, "resent", writeNow, writeNow)
			return err
		}, state{inviteGone: true}},
		{"accepted meanwhile", func(ctx context.Context, tx *store.Tx, u store.User, inv store.UserInvite) error {
			if _, err := store.ClaimInvite(ctx, tx, inv.ID, writeNow); err != nil {
				return err
			}
			return store.AcceptInviteUser(ctx, tx, u.ID, "Jane", "$2y$04$chosen", writeNow)
		}, state{}},
		{"password changed meanwhile", func(ctx context.Context, tx *store.Tx, u store.User, inv store.UserInvite) error {
			_, err := store.RehashPassword(ctx, tx, u.ID, u.Password, "$2y$04$other", writeNow)
			return err
		}, state{}},
		// The stub row is unchanged in these two, so only the invite's own
		// guards keep it.
		{"claimed, stub unchanged", func(ctx context.Context, tx *store.Tx, u store.User, inv store.UserInvite) error {
			_, err := store.ClaimInvite(ctx, tx, inv.ID, writeNow)
			return err
		}, state{}},
		{"token replaced, stub unchanged", func(ctx context.Context, tx *store.Tx, u store.User, inv store.UserInvite) error {
			_, err := tx.ExecContext(ctx, `UPDATE user_invites SET token = 'other' WHERE id = ?`, inv.ID)
			return err
		}, state{inviteGone: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := storetest.Open(t, sqlite.Default)
			ctx := context.Background()
			u := insertUser(t, db, "a@example.com", "", writeNow)
			inv := insertInvite(t, db, u.ID, "tok", writeNow.Add(time.Hour))
			if c.change != nil {
				writeTx(t, db, func(ctx context.Context, tx *store.Tx) error { return c.change(ctx, tx, u, inv) })
			}
			var got state
			writeTx(t, db, func(ctx context.Context, tx *store.Tx) (err error) {
				got.undone, err = store.UndoInvite(ctx, tx, inv.ID, "tok", u.ID, u.Password)
				return err
			})
			_, ok, err := store.UserByID(ctx, db.Read(), u.ID)
			if err != nil {
				t.Fatal(err)
			}
			got.userGone = !ok
			_, ok, err = store.InviteByToken(ctx, db.Read(), "tok")
			if err != nil {
				t.Fatal(err)
			}
			got.inviteGone = !ok
			if got != c.want {
				t.Fatalf("after undo: %+v, want %+v", got, c.want)
			}
			if n, err := store.CountRows(ctx, db.Read(), "user_invites"); err != nil || (!c.want.undone && n != 1) {
				t.Fatalf("invite rows = %d, %v; an invite the undo may not take must stay", n, err)
			}
		})
	}
}

func TestStore_RestoreInviteSequencesOnlyWhenHighest(t *testing.T) {
	ctx := context.Background()
	t.Run("put back", func(t *testing.T) {
		db := storetest.Open(t, sqlite.Default)
		insertInvite(t, db, insertUser(t, db, "first@example.com", "", writeNow).ID, "first", writeNow.Add(time.Hour))
		users, invites, err := store.InviteSequences(ctx, db.Read())
		if err != nil || users != 1 || invites != 1 {
			t.Fatalf("sequences = %d, %d, %v", users, invites, err)
		}
		u := insertUser(t, db, "stub@example.com", "", writeNow)
		inv := insertInvite(t, db, u.ID, "stub", writeNow.Add(time.Hour))
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
			if ok, err := store.UndoInvite(ctx, tx, inv.ID, "stub", u.ID, u.Password); err != nil || !ok {
				t.Fatalf("undo: %v, %v", ok, err)
			}
			return store.RestoreInviteSequences(ctx, tx, users, invites)
		})
		if gu, gi := sequences(t, db); gu != 1 || gi != 1 {
			t.Fatalf("sequences after restore = %d, %d, want 1, 1", gu, gi)
		}
		if next := insertUser(t, db, "next@example.com", "", writeNow); next.ID != 2 {
			t.Fatalf("next user id = %d, want 2 (as PHP's rollback leaves it)", next.ID)
		}
	})
	t.Run("a higher row took an id meanwhile", func(t *testing.T) {
		db := storetest.Open(t, sqlite.Default)
		users, invites, _ := store.InviteSequences(ctx, db.Read())
		u := insertUser(t, db, "stub@example.com", "", writeNow)
		inv := insertInvite(t, db, u.ID, "stub", writeNow.Add(time.Hour))
		other := insertUser(t, db, "other@example.com", "", writeNow)
		insertInvite(t, db, other.ID, "other", writeNow.Add(time.Hour))
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
			if _, err := store.UndoInvite(ctx, tx, inv.ID, "stub", u.ID, u.Password); err != nil {
				return err
			}
			return store.RestoreInviteSequences(ctx, tx, users, invites)
		})
		if gu, gi := sequences(t, db); gu != 2 || gi != 2 {
			t.Fatalf("sequences = %d, %d, want 2, 2 (left as they were)", gu, gi)
		}
	})
	t.Run("a higher row took an id after earlier rows", func(t *testing.T) {
		db := storetest.Open(t, sqlite.Default)
		insertInvite(t, db, insertUser(t, db, "first@example.com", "", writeNow).ID, "first", writeNow.Add(time.Hour))
		users, invites, err := store.InviteSequences(ctx, db.Read())
		if err != nil || users != 1 || invites != 1 {
			t.Fatalf("sequences = %d, %d, %v", users, invites, err)
		}
		u := insertUser(t, db, "stub@example.com", "", writeNow)
		inv := insertInvite(t, db, u.ID, "stub", writeNow.Add(time.Hour))
		other := insertUser(t, db, "other@example.com", "", writeNow)
		insertInvite(t, db, other.ID, "other", writeNow.Add(time.Hour))
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
			if ok, err := store.UndoInvite(ctx, tx, inv.ID, "stub", u.ID, u.Password); err != nil || !ok {
				t.Fatalf("undo: %v, %v", ok, err)
			}
			return store.RestoreInviteSequences(ctx, tx, users, invites)
		})
		if gu, gi := sequences(t, db); gu != 3 || gi != 3 {
			t.Fatalf("sequences = %d, %d, want 3, 3 (left as they were, or an id would be reused)", gu, gi)
		}
	})
	t.Run("no sequence row before", func(t *testing.T) {
		db := storetest.Open(t, sqlite.Default)
		users, invites, err := store.InviteSequences(ctx, db.Read())
		if err != nil || users != 0 || invites != 0 {
			t.Fatalf("sequences of an empty database = %d, %d, %v", users, invites, err)
		}
		u := insertUser(t, db, "stub@example.com", "", writeNow)
		inv := insertInvite(t, db, u.ID, "stub", writeNow.Add(time.Hour))
		writeTx(t, db, func(ctx context.Context, tx *store.Tx) error {
			if _, err := store.UndoInvite(ctx, tx, inv.ID, "stub", u.ID, u.Password); err != nil {
				return err
			}
			return store.RestoreInviteSequences(ctx, tx, users, invites)
		})
		if gu, gi := sequences(t, db); gu != -1 || gi != -1 {
			t.Fatalf("sequence rows = %d, %d, want none", gu, gi)
		}
	})
}
