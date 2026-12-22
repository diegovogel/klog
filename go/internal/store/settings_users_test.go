package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/sqlite"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
)

// The queries of the settings page and its account form.

// settingsUsers inserts an active member, an admin with an accepted invite,
// an invitee and a deactivated member, and returns them in that order.
func settingsUsers(t *testing.T, db *store.DB) (active, accepted, invited, gone store.User) {
	t.Helper()
	ctx := context.Background()
	active = insertUser(t, db, "c-active@example.com", store.RoleMember, writeNow)
	accepted = insertUser(t, db, "a-accepted@example.com", store.RoleAdmin, writeNow)
	invited = insertUser(t, db, "b-invited@example.com", store.RoleMember, writeNow)
	gone = insertUser(t, db, "d-gone@example.com", store.RoleMember, writeNow)
	write := func(q string, args ...any) {
		if err := db.Write(ctx, func(tx *store.Tx) error {
			_, err := tx.ExecContext(ctx, q, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	write(`INSERT INTO user_invites (user_id, token, expires_at, accepted_at) VALUES (?, 'one', '2030-01-01 00:00:00', '2026-01-01 00:00:00')`, accepted.ID)
	write(`INSERT INTO user_invites (user_id, token, expires_at) VALUES (?, 'two', '2030-01-01 00:00:00')`, invited.ID)
	write(`UPDATE users SET deactivated_at = '2026-01-02 00:00:00' WHERE id = ?`, gone.ID)
	return
}

func TestSettingsUsers_OrderedByNameWithTheirInvites(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	active, accepted, invited, gone := settingsUsers(t, db)
	got, err := store.SettingsUsers(context.Background(), db.Read())
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, u := range got {
		ids = append(ids, u.ID)
	}
	if want := []int64{accepted.ID, invited.ID, active.ID, gone.ID}; !slices.Equal(ids, want) {
		t.Fatalf("order %v, want %v", ids, want)
	}
	if a := got[0]; !a.Invited || !a.InviteAcceptedAt.Valid || a.Role != store.RoleAdmin || a.Name != accepted.Name || a.Email != accepted.Email {
		t.Errorf("accepted %+v", a)
	}
	if i := got[1]; !i.Invited || i.InviteAcceptedAt.Valid {
		t.Errorf("invited %+v", i)
	}
	if a := got[2]; a.Invited || a.DeactivatedAt.Valid {
		t.Errorf("active %+v", a)
	}
	if !got[3].DeactivatedAt.Valid {
		t.Errorf("deactivated %+v", got[3])
	}
}

func TestEmailTaken_AnotherUsersAddressInAnyLetterCase(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", store.RoleMember, writeNow)
	other := insertUser(t, db, "b@example.com", store.RoleMember, writeNow)
	for _, c := range []struct {
		email  string
		except int64
		taken  bool
	}{
		{"b@example.com", u.ID, true},
		{"a@example.com", u.ID, false},
		{"B@Example.COM", u.ID, true},
		{"b@example.com", other.ID, false},
		{"B@example.com", other.ID, false},
		{"c@example.com", u.ID, false},
	} {
		if got, err := store.EmailTaken(context.Background(), db.Read(), c.email, c.except); got != c.taken || err != nil {
			t.Errorf("%s but for %d: %v, %v", c.email, c.except, got, err)
		}
	}
}

func TestMayGetErrorMail_ActiveWithNoPendingInvite(t *testing.T) {
	db := storetest.Open(t, sqlite.Default)
	active, accepted, invited, gone := settingsUsers(t, db)
	for email, may := range map[string]bool{
		active.Email: true, accepted.Email: true, invited.Email: false, gone.Email: false,
		"C-ACTIVE@example.com": false, "nobody@example.com": false, "": false,
	} {
		if got, err := store.MayGetErrorMail(context.Background(), db.Read(), email); got != may || err != nil {
			t.Errorf("%q: %v, %v", email, got, err)
		}
	}
}

func TestUpdateUserProfile_WritesOnlyAChange(t *testing.T) {
	ctx := context.Background()
	db := storetest.Open(t, sqlite.Default)
	u := insertUser(t, db, "a@example.com", store.RoleMember, writeNow)
	save := func(name, email store.Text) store.User {
		if err := db.Write(ctx, func(tx *store.Tx) error {
			return store.UpdateUserProfile(ctx, tx, u.ID, name, email, writeNow.Add(time.Hour))
		}); err != nil {
			t.Fatal(err)
		}
		return readUser(t, db, u.ID)
	}
	if got := save(store.Text{}, store.Text{}); got != u {
		t.Errorf("an unchanged profile was written: %+v", got)
	}
	got := save(store.NewText("Ana"), store.Text{})
	if got.Name != "Ana" || got.Email != u.Email || got.UpdatedAt == u.UpdatedAt || got.Password != u.Password || got.SessionEpoch != u.SessionEpoch {
		t.Errorf("after a new name: %+v", got)
	}
	if got = save(store.Text{}, store.NewText("b@example.com")); got.Name != "Ana" || got.Email != "b@example.com" {
		t.Errorf("after a new address: %+v", got)
	}
}
