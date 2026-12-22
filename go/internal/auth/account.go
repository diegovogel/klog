package auth

import (
	"context"

	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// The settings page's account actions (AccountSettingsController and
// User::changePassword, architecture 5.2).

// UpdateProfile is the account form's save, as Eloquent saves the model the
// request loaded (u): only a value that differs from u's is written, so
// saving a name does not put back an address another request has changed
// since. A new address that another user has is ErrEmailTaken.
func (s *Service) UpdateProfile(ctx context.Context, u store.User, name, email string) error {
	var newName, newEmail store.Text
	if name != u.Name {
		newName = store.NewText(name)
	}
	if email != u.Email {
		newEmail = store.NewText(email)
	}
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		if newEmail.Valid {
			if err := freeEmail(tx, email, u.ID); err != nil {
				return err
			}
		}
		return store.UpdateUserProfile(tx.Context(), tx, u.ID, newName, newEmail, s.o.Now())
	})
}

// ChangePassword is the password form: User::changePassword, keeping sess,
// which gets a new id (session()->migrate(true)) in the same Write. Every
// other session, remember cookie and remembered device dies, and a pending
// invite goes: its link could set another password. A sess that an earlier
// revocation made stale is session.ErrEpochMoved, one whose row is gone is
// session.ErrGone, and then nothing is written.
func (s *Service) ChangePassword(ctx context.Context, sess *session.Session, u store.User, password string) error {
	hash, err := s.castHashed(ctx, password)
	if err != nil {
		return err
	}
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		if err := store.DeletePendingInvites(tx.Context(), tx, u.ID); err != nil {
			return err
		}
		r := Revocation{Password: store.NewText(hash), CycleToken: true, DeleteDevices: true}
		if _, err := s.Revoke(tx.Context(), tx, u.ID, r, Keep{Session: sess}); err != nil {
			return err
		}
		return s.o.Sessions.Migrate(tx, sess)
	})
}

// LogOutOtherDevices is logoutOtherDevices and revokeSessions(everyDevice:
// false): the password is hashed again, which voids every remember cookie,
// every other session goes stale and every remembered device is forgotten
// but the one deviceToken names (the two_factor_remember cookie, "" for
// none). sess gets a new id and lives on; the remember token is not cycled,
// so this device's remember cookie can be issued again from the returned
// row. The errors for sess are ChangePassword's.
func (s *Service) LogOutOtherDevices(ctx context.Context, sess *session.Session, u store.User, password, deviceToken string) (store.User, error) {
	hash, err := s.HashPassword(ctx, password)
	if err != nil {
		return store.User{}, err
	}
	keep := Keep{Session: sess}
	if deviceToken != "" {
		keep.DeviceHash = DeviceHash(deviceToken)
	}
	var row store.User
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		r := Revocation{Password: store.NewText(hash), DeleteDevices: true}
		if _, err := s.Revoke(tx.Context(), tx, u.ID, r, keep); err != nil {
			return err
		}
		if err := s.o.Sessions.Migrate(tx, sess); err != nil {
			return err
		}
		row, err = lockedUser(tx, u.ID)
		return err
	})
	if err != nil {
		return store.User{}, err
	}
	return row, nil
}
