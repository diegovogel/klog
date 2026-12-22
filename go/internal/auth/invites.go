package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/diegovogel/klog/internal/mail"
	"github.com/diegovogel/klog/internal/secret"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
)

// UserInviteService (architecture 5.5): an invite is a stub user with a
// random password and a single-use token, mailed as a link to
// /invites/{token}. Go sends every mail after the Write that stored what it
// carries, where PHP sends inside its transaction and lets a send failure
// roll it back, so a failed send here is undone by a second Write.

// InviteDays is UserInviteService::EXPIRATION_DAYS.
const InviteDays = 2

// InviteTokenLength is UserInviteService::TOKEN_LENGTH.
const InviteTokenLength = 64

// stubPasswordLength is the Str::random(40) an invited user's password is
// made from until they accept.
const stubPasswordLength = 40

// NewInvite is a user to invite. An empty Role means member.
type NewInvite struct {
	Name, Email string
	Role        store.UserRole
}

// RefusedError is InviteRefusedException: a resend that does not apply to
// the user. Message is the text the settings page shows under `invite`.
type RefusedError struct{ Message string }

func (e *RefusedError) Error() string { return e.Message }

// The resend refusals, in the order UserInviteService::resend checks them.
const (
	refusedDeactivated = "Reactivate the user before resending their invite."
	refusedNotInvited  = "This user was not invited; cannot resend an invite."
	refusedAccepted    = "User has already accepted their invite."
)

// ErrEmailTaken is a write that found its address in use
// (store.EmailTaken): another request took it after this one's rules ran
// (D123, D124).
var ErrEmailTaken = errors.New("auth: the email is already in use")

// ErrInviteConsumed is InviteAlreadyConsumedException: another accept
// claimed the invite first (a 404 in the controller).
var ErrInviteConsumed = errors.New("invite already consumed")

// inviteExpiry is now()->addDays(EXPIRATION_DAYS) as stored: whole seconds,
// which is also what the mail reads back from the model attribute.
func inviteExpiry(now time.Time) time.Time {
	return now.UTC().Add(InviteDays * 24 * time.Hour).Truncate(time.Second)
}

// newInviteToken is generateToken: a 64-character Str::random that no
// invite holds yet. q is the Write's transaction or the read pool.
func (s *Service) newInviteToken(ctx context.Context, q store.Querier) (string, error) {
	for {
		token, err := secret.Alphanumeric(s.o.Rand, InviteTokenLength)
		if err != nil {
			return "", fmt.Errorf("auth: invite token: %w", err)
		}
		_, taken, err := store.InviteByToken(ctx, q, token)
		if err != nil {
			return "", err
		}
		if !taken {
			return token, nil
		}
	}
}

// inviteMail is the UserInvited mailable for the invite, rendered now. The
// expiry is the stored whole second and now keeps its sub-second part, as
// Carbon's diffForHumans sees them.
func (s *Service) inviteMail(to, name, acceptURL string, inv store.UserInvite) (mail.Message, error) {
	expires, err := store.ParseTime(inv.ExpiresAt)
	if err != nil {
		return mail.Message{}, err
	}
	return mail.UserInvited(s.o.Site, to, name, acceptURL, expires, s.o.Now())
}

// sendInvite renders and sends the invite mail.
func (s *Service) sendInvite(ctx context.Context, u store.User, inv store.UserInvite, acceptURL func(string) string) error {
	m, err := s.inviteMail(u.Email, u.Name, acceptURL(inv.Token), inv)
	if err != nil {
		return err
	}
	return s.o.Mail.Send(ctx, m)
}

// Invite is UserInviteService::invite. The stub password is hashed before
// the Write; one Write inserts the user and the invite; the mail goes out
// after it commits. When the send fails, a compensating Write deletes the
// invite and the user, but only while both are still what this call wrote
// (a resend or an accept that ran during the send wins), and then puts the
// AUTOINCREMENT sequences back where PHP's rollback would leave them, unless
// a later row took a higher id (D35). The send error is returned. The loser
// of two parallel invites for one address finds it taken before any mail:
// ErrEmailTaken.
func (s *Service) Invite(ctx context.Context, in NewInvite, acceptURL func(token string) string) (store.UserInvite, error) {
	stub, err := secret.Alphanumeric(s.o.Rand, stubPasswordLength)
	if err != nil {
		return store.UserInvite{}, fmt.Errorf("auth: invite stub password: %w", err)
	}
	stubHash, err := s.HashPassword(ctx, stub)
	if err != nil {
		return store.UserInvite{}, err
	}
	var (
		u                    store.User
		inv                  store.UserInvite
		usersSeq, invitesSeq int64
	)
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		tctx := tx.Context()
		if err := freeEmail(tx, in.Email, 0); err != nil {
			return err
		}
		// Read inside the Write, right before the inserts, so the values
		// are the ones a rollback of exactly these inserts would restore.
		var err error
		if usersSeq, invitesSeq, err = store.InviteSequences(tctx, tx); err != nil {
			return err
		}
		now := s.o.Now()
		id, err := store.InsertUser(tctx, tx, store.NewUserRow{Name: in.Name, Email: in.Email, Password: stubHash, Role: in.Role}, now)
		// The driver's text names the column that was not unique.
		if err != nil && s.o.DB.IsUnique(err) && strings.Contains(err.Error(), "users.email") {
			return fmt.Errorf("%w: %w", ErrEmailTaken, err)
		}
		if err != nil {
			return err
		}
		var ok bool
		if u, ok, err = store.UserByID(tctx, tx, id); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("auth: invited user %d vanished after its insert", id)
		}
		token, err := s.newInviteToken(tctx, tx)
		if err != nil {
			return err
		}
		inv, err = store.InsertInvite(tctx, tx, id, token, inviteExpiry(now), now)
		return err
	})
	if err != nil {
		return store.UserInvite{}, err
	}
	if sendErr := s.sendInvite(ctx, u, inv, acceptURL); sendErr != nil {
		if err := s.undoInvite(ctx, inv, stubHash, usersSeq, invitesSeq); err != nil {
			s.o.Logger.LogAttrs(ctx, slog.LevelError, "auth: undoing a failed invite", slog.Int64("user", u.ID), slog.Any("err", err))
			return store.UserInvite{}, errors.Join(sendErr, err)
		}
		return store.UserInvite{}, sendErr
	}
	return inv, nil
}

// undoInvite is the compensating Write after a failed invite send. It runs
// even when the request was cancelled (a cancelled send is one way to get
// here).
func (s *Service) undoInvite(ctx context.Context, inv store.UserInvite, stubHash string, usersSeq, invitesSeq int64) error {
	return s.o.DB.Write(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		deleted, err := store.UndoInvite(tx.Context(), tx, inv.ID, inv.Token, inv.UserID, stubHash)
		if err != nil || !deleted {
			return err
		}
		return store.RestoreInviteSequences(tx.Context(), tx, usersSeq, invitesSeq)
	})
}

// resendRefusal is UserInviteService::resend's guards, in its order.
func resendRefusal(u store.User, inv store.UserInvite, invited bool) error {
	switch {
	case u.DeactivatedAt.Valid:
		return &RefusedError{refusedDeactivated}
	case !invited:
		return &RefusedError{refusedNotInvited}
	case inv.AcceptedAt.Valid:
		return &RefusedError{refusedAccepted}
	}
	return nil
}

// ResendInvite is UserInviteService::resend: refused (RefusedError) for a
// deactivated user, a user who was never invited, or an accepted invite.
// Otherwise the new invite is mailed FIRST, and only after the send
// succeeded one Write checks the guards again and swaps the old invite for
// the new one. A failed send writes nothing, so the old link stays valid
// (as PHP's rollback); a refusal found in the Write is returned and the
// mailed link never works.
func (s *Service) ResendInvite(ctx context.Context, userID int64, acceptURL func(string) string) (store.UserInvite, error) {
	read := s.o.DB.Read()
	u, ok, err := store.UserByID(ctx, read, userID)
	if err != nil {
		return store.UserInvite{}, err
	}
	if !ok {
		return store.UserInvite{}, fmt.Errorf("auth: resend invite to user %d: %w", userID, store.ErrNoUser)
	}
	old, invited, err := store.InviteByUser(ctx, read, userID)
	if err != nil {
		return store.UserInvite{}, err
	}
	if err := resendRefusal(u, old, invited); err != nil {
		return store.UserInvite{}, err
	}
	token, err := s.newInviteToken(ctx, read)
	if err != nil {
		return store.UserInvite{}, err
	}
	now := s.o.Now()
	inv := store.UserInvite{UserID: userID, Token: token, ExpiresAt: store.FormatTime(inviteExpiry(now))}
	if err := s.sendInvite(ctx, u, inv, acceptURL); err != nil {
		return store.UserInvite{}, err
	}
	// The link is out: it is stored also when the send's context has ended
	// since.
	err = s.o.DB.Write(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		tctx := tx.Context()
		u, err := lockedUser(tx, userID)
		if err != nil {
			return err
		}
		current, invited, err := store.InviteByUser(tctx, tx, userID)
		if err != nil {
			return err
		}
		if err := resendRefusal(u, current, invited); err != nil {
			return err
		}
		// user_invites.user_id is unique: the old row goes first.
		if err := store.DeleteInvite(tctx, tx, current.ID); err != nil {
			return err
		}
		inv, err = store.InsertInvite(tctx, tx, userID, token, inviteExpiry(now), now)
		return err
	})
	if err != nil {
		return store.UserInvite{}, err
	}
	return inv, nil
}

// InviteByToken is InviteController::findUsable: the invite with that token
// and its user, ok only when the invite is not accepted, not expired (Carbon
// isPast is a strict "before now": an invite expiring this very instant is
// still usable) and its user is not deactivated.
func (s *Service) InviteByToken(ctx context.Context, token string) (store.UserInvite, store.User, bool, error) {
	read := s.o.DB.Read()
	inv, ok, err := store.InviteByToken(ctx, read, token)
	if err != nil || !ok {
		return store.UserInvite{}, store.User{}, false, err
	}
	expires, err := store.ParseTime(inv.ExpiresAt)
	if err != nil {
		return store.UserInvite{}, store.User{}, false, err
	}
	if inv.AcceptedAt.Valid || expires.Before(s.o.Now()) {
		return store.UserInvite{}, store.User{}, false, nil
	}
	u, ok, err := store.UserByID(ctx, read, inv.UserID)
	if err != nil {
		return store.UserInvite{}, store.User{}, false, err
	}
	if !ok {
		// user_invites.user_id cascades on delete, so this cannot happen;
		// PHP would fail rendering $invite->user->email on GET (a 500), and
		// answer the POST with a 404 (accept's firstOrFail rolls back).
		return store.UserInvite{}, store.User{}, false, fmt.Errorf("auth: invite %d: %w", inv.ID, store.ErrNoUser)
	}
	if u.DeactivatedAt.Valid {
		return store.UserInvite{}, store.User{}, false, nil
	}
	return inv, u, true, nil
}

// AcceptInvite is UserInviteService::accept followed by the controller's
// Auth::login: the password is hashed before the Write (Hash::make, so a
// NUL byte is "Bcrypt hashing not supported.", a 500); then one Write
// claims the invite (ErrInviteConsumed when another accept already did),
// sets the name, the password and email_verified_at, reads the users row
// back (PHP's fresh()) and, last, signs sess in at that row's epoch. The
// expiry is not checked again: InviteByToken just did, as findUsable.
//
// The design passed an invite id; the invite itself is taken instead, as
// PHP's accept(UserInvite $invite) does, since the user to update is the
// invite's user_id.
func (s *Service) AcceptInvite(ctx context.Context, sess *session.Session, inv store.UserInvite, name, pw string) (store.User, error) {
	hash, err := s.HashPassword(ctx, pw)
	if err != nil {
		return store.User{}, err
	}
	var u store.User
	err = s.o.DB.Write(ctx, func(tx *store.Tx) error {
		tctx := tx.Context()
		now := s.o.Now()
		claimed, err := store.ClaimInvite(tctx, tx, inv.ID, now)
		if err != nil {
			return err
		}
		if !claimed {
			return ErrInviteConsumed
		}
		if err := store.AcceptInviteUser(tctx, tx, inv.UserID, name, hash, now); err != nil {
			return err
		}
		if u, err = lockedUser(tx, inv.UserID); err != nil {
			return err
		}
		return s.o.Sessions.Login(tx, sess, u.ID, u.SessionEpoch)
	})
	if err != nil {
		return store.User{}, err
	}
	return u, nil
}

// PurgeExpiredInvites is UserInviteService::purgeExpired: every unaccepted
// invite whose expiry has passed is deleted, and its user too when the user
// has no memories. It returns how many invites it deleted.
//
// PHP counts memories through withCount, which skips trashed ones, so a
// stub user whose only memories are trashed fails its delete on the
// memories.user_id RESTRICT key and the exception ends the loop. Go counts
// every memory row (D49): that user is kept without an error and the loop
// goes on. The rows left for that invite are the same as PHP's.
func (s *Service) PurgeExpiredInvites(ctx context.Context) (int, error) {
	var n int
	err := s.o.DB.Write(ctx, func(tx *store.Tx) error {
		tctx := tx.Context()
		n = 0
		expired, err := store.ExpiredInvites(tctx, tx, s.o.Now())
		if err != nil {
			return err
		}
		for _, inv := range expired {
			if err := store.DeleteInvite(tctx, tx, inv.ID); err != nil {
				return err
			}
			memories, err := store.UserMemoryCount(tctx, tx, inv.UserID)
			if err != nil {
				return err
			}
			if memories == 0 {
				if err := store.DeleteUser(tctx, tx, inv.UserID); err != nil {
					return err
				}
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}
