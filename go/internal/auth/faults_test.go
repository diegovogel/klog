package auth_test

// Every database call of every auth operation, failed in turn (a full disk
// or an I/O error can fail any of them): the operation reports it, says yes
// to nothing, and leaves the accounts, invites, devices, settings, sessions
// and emailed codes as they were. The throttle and challenge counters are
// left out: an attempt reserved before the failure stays counted (D18).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/diegovogel/klog/internal/auth"
	"github.com/diegovogel/klog/internal/session"
	"github.com/diegovogel/klog/internal/store"
	"github.com/diegovogel/klog/internal/storetest"
	"github.com/diegovogel/klog/internal/testkit"
)

// faultOp readies one run of the operation (the session and rows its caller
// would hand it, read while nothing fails) and returns the run.
type faultOp func() faultRun

// faultRun calls the operation. sess is the session it worked on, nil when
// it takes none; granted is true when it answered yes (signed in, verified,
// found).
type faultRun func() (sess *session.Session, granted bool, err error)

// faultCase sets up the state an operation needs and returns it.
type faultCase func(t *testing.T, a *testkit.App, s *auth.Service) faultOp

// stored is everything a failed operation must leave as it was.
func stored(t *testing.T, a *testkit.App) string {
	t.Helper()
	var b strings.Builder
	for _, query := range []string{
		`SELECT * FROM users ORDER BY id`,
		`SELECT * FROM user_invites ORDER BY id`,
		`SELECT * FROM two_factor_remembered_devices ORDER BY id`,
		`SELECT * FROM app_settings ORDER BY id`,
		`SELECT id_hash, user_id, auth_epoch, two_factor_ok FROM sessions ORDER BY id_hash`,
		`SELECT * FROM kv WHERE key LIKE 'two_factor_code:%' ORDER BY key`,
		`SELECT * FROM sqlite_sequence WHERE name IN ('users', 'user_invites') ORDER BY name`,
	} {
		rows, err := a.Store.Read().QueryContext(context.Background(), query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]sql.RawBytes, len(cols))
			into := make([]any, len(cols))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%q\n", values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

// oldHash is pw hashed at another cost than the app's, so a login rehashes.
func oldHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := auth.Bcrypt{}.Hash([]byte(pw), testkit.DefaultBcryptCost+1)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func faultAccept(token string) string { return "http://localhost/invites/" + token }

func TestFaults_AFailedCallLeavesNothingHalfDone(t *testing.T) {
	const email, fresh = "who@example.com", "a-new-password-1"
	ctx := context.Background()
	member := func(t *testing.T, a *testkit.App, opts ...testkit.UserOption) store.User {
		t.Helper()
		a.CreateUser(t, "admin@example.com", store.RoleAdmin)
		return a.CreateUser(t, email, store.RoleMember, opts...)
	}
	// plain is an operation that needs nothing readied for a run.
	plain := func(run faultRun) faultOp { return func() faultRun { return run } }
	// asGuest is one that signs a new guest session in.
	asGuest := func(t *testing.T, a *testkit.App, run func(*session.Session) (bool, error)) faultOp {
		return func() faultRun {
			sess := guestSession(t, a)
			return func() (*session.Session, bool, error) {
				granted, err := run(sess)
				return sess, granted, err
			}
		}
	}
	login := func(remember bool, opts ...testkit.UserOption) faultCase {
		return func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			member(t, a, opts...)
			return asGuest(t, a, func(sess *session.Session) (bool, error) {
				res, err := s.Login(ctx, sess, auth.LoginInput{Email: email, Password: "password", IP: "192.0.2.1", Remember: remember})
				return res.User.ID != 0 || res.Remember != "", err
			})
		}
	}
	// invited is a member with a pending invite.
	invited := func(t *testing.T, a *testkit.App) (store.User, store.UserInvite) {
		u := member(t, a)
		return u, inviteInsert(t, a, u.ID, inviteToken('a'), a.Clock().Now().Add(48*time.Hour))
	}
	// devices gives u a signed-in session and two remembered devices.
	devices := func(t *testing.T, a *testkit.App, u store.User) *session.Session {
		sess := signIn(t, a, u)
		a.Sensitive("device-one", "device-two")
		expires := a.Clock().Now().Add(24 * time.Hour)
		write(t, a, func(tx *store.Tx) error {
			for _, token := range []string{"device-one", "device-two"} {
				if err := store.InsertDevice(tx.Context(), tx, u.ID, auth.DeviceHash(token), expires, a.Clock().Now()); err != nil {
					return err
				}
			}
			return nil
		})
		return sess
	}
	// signedIn is an operation on a signed-in session, loaded as a new
	// request loads it, with the user row as that request reads it.
	signedIn := func(t *testing.T, a *testkit.App, u store.User, sess *session.Session,
		run func(*session.Session, store.User) (bool, error)) faultOp {
		return func() faultRun {
			cur, ok := reload(t, a, sess)
			if !ok {
				t.Fatal("the session is gone")
			}
			now := a.User(t, u.ID)
			return func() (*session.Session, bool, error) {
				granted, err := run(cur, now)
				return cur, granted, err
			}
		}
	}
	// does is an operation with no session that answers only an error, on a
	// member with a session and remembered devices for it to end.
	does := func(fn func(a *testkit.App, s *auth.Service, u store.User) error, opts ...testkit.UserOption) faultCase {
		return func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a, opts...)
			devices(t, a, u)
			return func() faultRun {
				now := a.User(t, u.ID)
				return func() (*session.Session, bool, error) { return nil, false, fn(a, s, now) }
			}
		}
	}

	cases := map[string]faultCase{
		"login":               login(false),
		"login with remember": login(true, testkit.NoRememberToken()),
		"login that rehashes": login(true, testkit.PasswordHash(oldHash(t, "password"))),
		"login by remember cookie": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			cookie := s.RememberValue(member(t, a))
			return asGuest(t, a, func(sess *session.Session) (bool, error) {
				_, _, ok, err := s.LoginByRemember(ctx, sess, cookie)
				return ok, err
			})
		},
		"demo login": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			member(t, a)
			return asGuest(t, a, func(sess *session.Session) (bool, error) {
				u, err := s.DemoLogin(ctx, sess, email)
				return u.ID != 0, err
			})
		},
		"accept invite": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			_, inv := invited(t, a)
			a.Sensitive(fresh)
			return asGuest(t, a, func(sess *session.Session) (bool, error) {
				u, err := s.AcceptInvite(ctx, sess, inv, "Name", fresh)
				return u.ID != 0, err
			})
		},
		"logout": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a)
			return signedIn(t, a, u, signIn(t, a, u), func(cur *session.Session, now store.User) (bool, error) {
				return false, s.Logout(ctx, cur, &now)
			})
		},
		"invite": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			member(t, a)
			return plain(func() (*session.Session, bool, error) {
				inv, err := s.Invite(ctx, auth.NewInvite{Name: "New", Email: "new@example.com"}, faultAccept)
				return nil, inv.ID != 0, err
			})
		},
		"resend invite": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u, _ := invited(t, a)
			return plain(func() (*session.Session, bool, error) {
				inv, err := s.ResendInvite(ctx, u.ID, faultAccept)
				return nil, inv.ID != 0, err
			})
		},
		"find invite": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			_, inv := invited(t, a)
			return plain(func() (*session.Session, bool, error) {
				_, _, ok, err := s.InviteByToken(ctx, inv.Token)
				return nil, ok, err
			})
		},
		"purge invites": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a)
			inviteInsert(t, a, u.ID, inviteToken('a'), a.Clock().Now().Add(-365*24*time.Hour))
			return plain(func() (*session.Session, bool, error) {
				n, err := s.PurgeExpiredInvites(ctx)
				return nil, n != 0, err
			})
		},
		"create user": does(func(a *testkit.App, s *auth.Service, _ store.User) error {
			a.Sensitive(fresh)
			_, err := s.CreateUser(ctx, auth.NewUser{Name: "New", Email: "new@example.com", Password: fresh})
			return err
		}),
		"reset password": does(func(a *testkit.App, s *auth.Service, u store.User) error {
			a.Sensitive(fresh)
			return s.ResetPassword(ctx, u.ID, fresh)
		}),
		"deactivate": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			return s.Deactivate(ctx, u.ID)
		}),
		"deactivate the last admin": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			// The admin is the row before the member's.
			if err := s.Deactivate(ctx, u.ID-1); !errors.Is(err, auth.ErrLastActiveAdmin) {
				return err
			}
			return nil
		}),
		"reactivate": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			return s.Reactivate(ctx, u.ID)
		}, testkit.Deactivated()),
		"change role": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			_, err := s.ChangeRole(ctx, u.ID, store.RoleAdmin)
			return err
		}),
		"update profile": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			return s.UpdateProfile(ctx, u, "Other", "other@example.com")
		}),
		"save remember days": does(func(_ *testkit.App, s *auth.Service, _ store.User) error {
			return s.SaveRememberDays(ctx, 7)
		}),
		"remember a device": does(func(a *testkit.App, s *auth.Service, u store.User) error {
			token, _, err := s.RememberDevice(ctx, u.ID)
			a.Sensitive(token)
			return err
		}),
		"prune devices": does(func(a *testkit.App, s *auth.Service, _ store.User) error {
			a.Clock().Advance(48 * time.Hour)
			defer a.Clock().Advance(-48 * time.Hour)
			_, err := s.PruneExpiredDevices(ctx)
			return err
		}),
		"disable two-factor": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			return s.DisableTwoFactor(ctx, u.ID)
		}, testkit.TwoFactor(store.TwoFactorEmail)),
		"enable two-factor": does(func(a *testkit.App, s *auth.Service, u store.User) error {
			codes, err := s.EnableTwoFactor(ctx, u.ID, store.TwoFactorEmail, "", nil)
			a.Sensitive(codes...)
			if err != nil && codes != nil {
				return errors.New("codes shown though nothing was saved")
			}
			return err
		}),
		"regenerate recovery codes": does(func(a *testkit.App, s *auth.Service, u store.User) error {
			codes, err := s.RegenerateRecoveryCodes(ctx, u.ID, nil)
			a.Sensitive(codes...)
			if err != nil && codes != nil {
				return errors.New("codes shown though nothing was saved")
			}
			return err
		}),
		"change password": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u, _ := invited(t, a)
			a.Sensitive(fresh)
			return signedIn(t, a, u, devices(t, a, u), func(cur *session.Session, now store.User) (bool, error) {
				return false, s.ChangePassword(ctx, cur, now, fresh)
			})
		},
		"log out other devices": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a)
			return signedIn(t, a, u, devices(t, a, u), func(cur *session.Session, now store.User) (bool, error) {
				row, err := s.LogOutOtherDevices(ctx, cur, now, "password", "device-one")
				return row.ID != 0, err
			})
		},
		"check a remembered device": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a)
			devices(t, a, u)
			return plain(func() (*session.Session, bool, error) {
				ok, err := s.CheckRememberedDevice(ctx, u.ID, "device-one")
				return nil, ok, err
			})
		},
		"verify an emailed code": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a, testkit.TwoFactor(store.TwoFactorEmail))
			code, err := s.IssueEmailCode(ctx, u)
			if err != nil {
				t.Fatal(err)
			}
			return plain(func() (*session.Session, bool, error) {
				ok, err := s.Verify(ctx, u, code)
				return nil, ok, err
			})
		},
		"send an emailed code": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a, testkit.TwoFactor(store.TwoFactorEmail))
			return plain(func() (*session.Session, bool, error) { return nil, false, s.SendEmailCode(ctx, u) })
		},
		"spend a recovery code": func(t *testing.T, a *testkit.App, s *auth.Service) faultOp {
			u := member(t, a, testkit.TwoFactor(store.TwoFactorEmail), testkit.RecoveryCodes("AAAAA-BBBBB", "CCCCC-DDDDD"))
			return plain(func() (*session.Session, bool, error) {
				ok, err := s.SpendRecoveryCode(ctx, u, "ccccc-ddddd")
				return nil, ok, err
			})
		},
		"count a challenge": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			ok, err := s.ReserveChallenge(ctx, u.ID)
			if err != nil && ok {
				return errors.New("an attempt was allowed though it was not counted")
			}
			return err
		}),
		"clear the challenge": does(func(_ *testkit.App, s *auth.Service, u store.User) error {
			return s.ClearChallenge(ctx, u.ID)
		}),
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			faults := &storetest.Faults{}
			a := testkit.New(t, testkit.WithDriver(faults.Driver()))
			op := c(t, a, a.Auth())
			for n := 1; ; n++ {
				if n > 100 {
					t.Fatal("the operation never ran through")
				}
				// Past the login throttle's window.
				a.Clock().Advance(61 * time.Second)
				run := op()
				before := stored(t, a)
				faults.FailCall(n)
				sess, granted, err := run()
				if !faults.Disarm() {
					if err != nil {
						t.Fatalf("with no failure: %v", err)
					}
					if n == 1 {
						t.Fatal("the operation made no database call")
					}
					return
				}
				// The remember days are read with a fallback: the
				// configured number stands in, as PHP's catch does.
				if name == "remember a device" && err == nil && stored(t, a) != before {
					continue
				}
				if err == nil {
					t.Errorf("call %d failed and the operation reported success", n)
				}
				if granted {
					t.Errorf("call %d failed and the operation said yes", n)
				}
				// The failure is told as itself: it is what gets mailed, and
				// an outage must not read as a taken address.
				if err != nil && (!errors.Is(err, storetest.ErrFault) || errors.Is(err, auth.ErrEmailTaken)) {
					t.Errorf("call %d failed, the operation answered %v", n, err)
				}
				if sess != nil && sess.UserID != 0 && (strings.Contains(name, "login") || name == "accept invite") {
					t.Errorf("call %d failed and the session is signed in as user %d", n, sess.UserID)
				}
				// A logout may have cycled the token before the failure.
				if after := stored(t, a); after != before && name != "logout" {
					t.Errorf("call %d failed and something was written:\nbefore %s\nafter  %s", n, before, after)
					return
				}
			}
		})
	}
}
