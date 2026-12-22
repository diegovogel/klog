package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/diegovogel/klog/internal/store"
)

// The last-admin refusals: ChangeUserRoleCommand and
// UserManagementController::updateRole say the first,
// UserManagementController::deactivate the second.
var (
	ErrLastAdmin       = errors.New("At least one admin must remain.")
	ErrLastActiveAdmin = errors.New("At least one active admin must remain.")
)

// NewUser is a user to create (`klog user create`). Password is the plain
// password; an empty Role means member.
type NewUser struct {
	Name, Email, Password string
	Role                  store.UserRole
}

// NotNullError is SQLite's refusal of User::create when the name or the
// password is null: `klog user create` passes "" where PHP's ask and secret
// answer null to an empty line.
type NotNullError struct{ Column string }

func (e NotNullError) Error() string { return "NOT NULL constraint failed: users." + e.Column }

// CreateUser is User::create: the password goes through the hashed cast
// before the Write, then the row is inserted and read back. A taken email
// is ErrEmailTaken, checked inside the Write. An empty Name or Password
// is PHP's null: the cast skips a null password and runs when create()
// fills the attributes, so a hashing error comes before the INSERT's NOT
// NULL failure, which names the first null column (name, then password).
func (s *Service) CreateUser(ctx context.Context, in NewUser) (store.User, error) {
	var hash string
	if in.Password != "" {
		var err error
		if hash, err = s.castHashed(ctx, in.Password); err != nil {
			return store.User{}, err
		}
	}
	if in.Name == "" {
		return store.User{}, NotNullError{"name"}
	}
	if in.Password == "" {
		return store.User{}, NotNullError{"password"}
	}
	var u store.User
	err := s.o.DB.Write(ctx, func(tx *store.Tx) error {
		if err := freeEmail(tx, in.Email, 0); err != nil {
			return err
		}
		id, err := store.InsertUser(tx.Context(), tx, store.NewUserRow{Name: in.Name, Email: in.Email, Password: hash, Role: in.Role}, s.o.Now())
		if err != nil {
			return err
		}
		var ok bool
		if u, ok, err = store.UserByID(tx.Context(), tx, id); err == nil && !ok {
			err = fmt.Errorf("auth: user %d vanished after its insert", id)
		}
		return err
	})
	return u, err
}

// ResetPassword is User::changePassword with no session to keep
// (`klog user reset-password`): a new hash, a new remember_token, every
// remembered device forgotten, every session stale and a pending invite
// gone, in one Write. An invite left in place could set the password again,
// and the purge would delete the user.
func (s *Service) ResetPassword(ctx context.Context, userID int64, pw string) error {
	hash, err := s.castHashed(ctx, pw)
	if err != nil {
		return err
	}
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		if err := store.DeletePendingInvites(tx.Context(), tx, userID); err != nil {
			return err
		}
		_, err := s.Revoke(tx.Context(), tx, userID, Revocation{Password: store.NewText(hash), CycleToken: true, DeleteDevices: true}, Keep{})
		return err
	})
}

// ChangeRole sets a user's role and reports whether it changed (the same
// role writes nothing). Demoting the last active admin is ErrLastAdmin. The
// guard counts inside the Write, which in SQLite is exclusive, so two
// demotions cannot both pass it (the lockForUpdate of PHP).
func (s *Service) ChangeRole(ctx context.Context, userID int64, role store.UserRole) (changed bool, err error) {
	if _, err := store.ParseUserRole(string(role)); err != nil {
		return false, err
	}
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		u, err := lockedUser(tx, userID)
		if err != nil {
			return err
		}
		if u.Role == role {
			return nil
		}
		if err := lastAdminGuard(tx, u, role != store.RoleAdmin, ErrLastAdmin); err != nil {
			return err
		}
		changed = true
		return store.SetUserRole(tx.Context(), tx, userID, role, s.o.Now())
	})
	return changed, err
}

// Deactivate is UserManagementController::deactivate's transaction:
// refused for the last active admin, otherwise User::deactivate
// (deactivated_at, a new remember_token, every remembered device and every
// sessions row gone, the epoch bumped). Refusing to deactivate oneself is
// the handler's check.
func (s *Service) Deactivate(ctx context.Context, userID int64) error {
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		u, err := lockedUser(tx, userID)
		if err != nil {
			return err
		}
		if err := lastAdminGuard(tx, u, true, ErrLastActiveAdmin); err != nil {
			return err
		}
		_, err = s.Revoke(tx.Context(), tx, userID, Revocation{Deactivate: true, CycleToken: true, DeleteDevices: true}, Keep{})
		return err
	})
}

// Reactivate is User::reactivate: deactivated_at cleared (nothing written
// for an active user). The epoch stays, so sessions killed by the
// deactivation stay dead.
func (s *Service) Reactivate(ctx context.Context, userID int64) error {
	return s.o.DB.Write(ctx, func(tx *store.Tx) error {
		if _, err := lockedUser(tx, userID); err != nil {
			return err
		}
		return store.ReactivateUser(tx.Context(), tx, userID, s.o.Now())
	})
}

// freeEmail refuses (ErrEmailTaken) an address a user other than exceptID
// has. Inside the Write that stores it, no other write can take it first.
func freeEmail(tx *store.Tx, email string, exceptID int64) error {
	taken, err := store.EmailTaken(tx.Context(), tx, email, exceptID)
	if err != nil {
		return err
	}
	if taken {
		return ErrEmailTaken
	}
	return nil
}

// lockedUser reads the user inside the Write (PHP's lockForUpdate()->
// findOrFail).
func lockedUser(tx *store.Tx, userID int64) (store.User, error) {
	u, ok, err := store.UserByID(tx.Context(), tx, userID)
	if err != nil {
		return store.User{}, err
	}
	if !ok {
		return store.User{}, fmt.Errorf("auth: user %d: %w", userID, store.ErrNoUser)
	}
	return u, nil
}

// lastAdminGuard refuses with refusal when u is an active admin about to
// stop counting as one and is the only active admin.
func lastAdminGuard(tx *store.Tx, u store.User, losesAdmin bool, refusal error) error {
	if u.Role != store.RoleAdmin || u.DeactivatedAt.Valid || !losesAdmin {
		return nil
	}
	n, err := store.CountActiveAdmins(tx.Context(), tx)
	if err != nil {
		return err
	}
	if n <= 1 {
		return refusal
	}
	return nil
}
