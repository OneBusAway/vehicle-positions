package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// signInStores are the two ways a sign-in reaches the store. Both store what
// they sign in with hash.
var signInStores = []struct {
	name string
	// keeps is whether the sign-in has a refresh token to keep.
	keeps  bool
	signIn func(ctx context.Context, s *Store, user *model.User, hash string) (time.Time, error)
}{
	{"API", true, func(ctx context.Context, s *Store, user *model.User, hash string) (time.Time, error) {
		return s.CreateRefreshToken(signingThrough(ctx, audit.AuditViaAPI), hash, user, time.Now().Add(time.Hour))
	}},
	{"admin", false, func(ctx context.Context, s *Store, user *model.User, _ string) (time.Time, error) {
		return s.RecordSignIn(signingThrough(ctx, audit.AuditViaAdmin), user)
	}},
}

// TestStore_SignIn_AccountChangedMeanwhile: a sign-in checked against an account
// that has since ended its sign-ins is refused and leaves nothing behind. Any
// other change to the account leaves it be.
func TestStore_SignIn_AccountChangedMeanwhile(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx := context.Background()
	tests := []struct {
		name    string
		change  func(t *testing.T, userID int64) error
		refused bool
	}{
		{"its own password change", func(t *testing.T, userID int64) error { return storetest.OwnPasswordChange(t, store, userID)() }, true},
		{"a reset", func(_ *testing.T, userID int64) error {
			return store.SetUserPasswordAndRevokeSessions(ctx, userID, "new password")
		}, true},
		{"deactivated", func(_ *testing.T, userID int64) error {
			return store.SetUserActiveAndRevokeSessions(ctx, userID, false)
		}, true},
		{"deleted", func(_ *testing.T, userID int64) error {
			_, err := store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
			return err
		}, true},
		{"renamed", func(_ *testing.T, userID int64) error {
			_, err := store.UpdateUser(ctx, userID, "Ana Diaz", "aud-ana@example.org", model.RoleDriver)
			return err
		}, false},
		{"nothing", func(*testing.T, int64) error { return nil }, false},
	}
	for _, way := range signInStores {
		for _, tt := range tests {
			t.Run(way.name+": "+tt.name, func(t *testing.T) {
				fx := storetest.NewAuditFixture(t, store)
				user := storetest.CheckedUser(t, store, fx.UserID)
				require.NoError(t, tt.change(t, fx.UserID))
				mark := storetest.LastAuditID(t, store)
				before := time.Now()

				at, err := way.signIn(storetest.AsTestAdmin(), store, user, "aud-hash")

				if tt.refused {
					require.ErrorIs(t, err, ErrAccountChangedMeanwhile)
					assert.Zero(t, at)
					assert.Zero(t, storetest.CountRefreshRows(t, store, "aud-hash"))
					assert.Empty(t, storetest.AuditRowsAfter(t, store, mark))
					return
				}
				require.NoError(t, err)
				assert.WithinRange(t, at, before, time.Now())
				rows := storetest.AuditRowsAfter(t, store, mark)
				require.Len(t, rows, 1)
				assert.Equal(t, audit.AuditSignIn, rows[0].Action)
				if way.keeps {
					assert.Equal(t, 1, storetest.CountRefreshRows(t, store, "aud-hash"))
				}
			})
		}
	}
}

// holdUser parks every sign-in and every change that ends sign-ins of the
// account with userID, as holdVehicle parks starts. commit lets them on with
// what the holder wrote.
func holdUser(t *testing.T, userID int64, stmt string) (pid int, commit func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := dedicatedConn(t).Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	_, err = holder.Exec(ctx, stmt, userID)
	require.NoError(t, err)
	require.NoError(t, holder.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid))
	return pid, func() { require.NoError(t, holder.Commit(ctx)) }
}

// TestStore_SignIn_WaitsForAChange: a sign-in that comes while a change to the
// account is under way waits for it, and then goes by what it left. Its token
// counts as issued after it.
func TestStore_SignIn_WaitsForAChange(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	type signedIn struct {
		at  time.Time
		err error
	}
	tests := []struct {
		name, stmt string
		refused    bool
	}{
		{"a new password", "UPDATE users SET password_hash = 'another' WHERE id = $1", true},
		{"deactivation", "UPDATE users SET active = false WHERE id = $1", true},
		{"a change that fails", "SELECT 1 FROM users WHERE id = $1 FOR UPDATE", false},
	}
	for _, way := range signInStores {
		for _, tt := range tests {
			t.Run(way.name+": "+tt.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(storetest.AsTestAdmin(), 30*time.Second)
				defer cancel()
				fx := storetest.NewAuditFixture(t, store)
				user := storetest.CheckedUser(t, store, fx.UserID)
				pid, commit := holdUser(t, fx.UserID, tt.stmt)

				done := make(chan signedIn, 1)
				go func() {
					at, err := way.signIn(ctx, store, user, "aud-hash")
					done <- signedIn{at, err}
				}()
				require.Eventually(t, func() bool { return len(done) == 1 || blockedBehind(store, pid, 1) == 1 },
					5*time.Second, 10*time.Millisecond, "the sign-in neither finished nor waited")
				require.Empty(t, done, "the sign-in did not wait")
				released := time.Now()
				commit()

				got := <-done
				if tt.refused {
					require.ErrorIs(t, got.err, ErrAccountChangedMeanwhile)
					assert.Zero(t, storetest.CountRefreshRows(t, store, "aud-hash"))
					return
				}
				require.NoError(t, got.err)
				assert.False(t, got.at.Before(released), "signed in at %s, before the lock was had at %s", got.at, released)
			})
		}
	}
}

// TestStore_ChangeEndsASignInItWaitedFor: a change that ends an account's
// sign-ins and waited for one to be done ends that one too: its token is refused
// for good, when the account is active in its role again, and its refresh token
// is gone. So too when this server's clock and the database's disagree.
func TestStore_ChangeEndsASignInItWaitedFor(t *testing.T) {
	store := storetest.NewAuditTestStore(t)
	ctx, cancel := context.WithTimeout(storetest.AsTestAdmin(), 60*time.Second)
	defer cancel()
	tests := []struct {
		name   string
		change func(t *testing.T, userID int64) func() error
		undo   func(userID int64) error
		// endsToken and endsRefresh are what the change ends: a reset lets access
		// tokens run out, and a role change leaves a sign-in to renew in the role.
		endsToken, endsRefresh bool
	}{
		{"its own password change", func(t *testing.T, userID int64) func() error { return storetest.OwnPasswordChange(t, store, userID) },
			func(int64) error { return nil }, true, true},
		{"a reset", func(_ *testing.T, userID int64) func() error {
			return func() error { return store.SetUserPasswordAndRevokeSessions(ctx, userID, "new password") }
		}, func(int64) error { return nil }, false, true},
		{"deactivation", func(_ *testing.T, userID int64) func() error {
			return func() error { return store.SetUserActiveAndRevokeSessions(ctx, userID, false) }
		}, func(userID int64) error { return store.SetUserActiveAndRevokeSessions(ctx, userID, true) }, true, true},
		{"a role change", func(_ *testing.T, userID int64) func() error {
			return func() error {
				_, err := store.UpdateUser(ctx, userID, "Ana", "aud-ana@example.org", model.RoleAdmin)
				return err
			}
		}, func(userID int64) error {
			_, err := store.UpdateUser(ctx, userID, "Ana", "aud-ana@example.org", model.RoleDriver)
			return err
		}, true, false},
	}
	skews := []struct {
		name string
		by   time.Duration
	}{
		{"", 0},
		{"this server's clock ahead, ", 2 * time.Second},
		{"this server's clock behind, ", -2 * time.Second},
	}
	for _, skew := range skews {
		for _, way := range signInStores {
			for _, tt := range tests {
				t.Run(skew.name+way.name+": "+tt.name, func(t *testing.T) {
					store.SetClock(func() time.Time { return time.Now().Add(skew.by) })
					t.Cleanup(func() { store.SetClock(nil) })
					fx := storetest.NewAuditFixture(t, store)
					if tt.name == "a role change" {
						_, err := store.CreateUser(ctx, "Other Admin", fmt.Sprintf("other-admin-%d@example.org", time.Now().UnixNano()), "password123", model.RoleAdmin)
						require.NoError(t, err)
					}
					user := storetest.CheckedUser(t, store, fx.UserID)
					change := tt.change(t, fx.UserID)
					pid, commit := holdUser(t, fx.UserID, "SELECT 1 FROM users WHERE id = $1 FOR UPDATE")

					type result struct {
						at  time.Time
						err error
					}
					signedIn, changed := make(chan result, 1), make(chan error, 1)
					go func() {
						at, err := way.signIn(ctx, store, user, "aud-hash")
						signedIn <- result{at, err}
					}()
					require.Eventually(t, func() bool { return blockedBehind(store, pid, 1) == 1 },
						5*time.Second, 10*time.Millisecond, "the sign-in never waited")
					go func() { changed <- change() }()
					require.Eventually(t, func() bool { return blockedBehind(store, pid, 1)+blockedBehind(store, pid, 2) >= 2 },
						5*time.Second, 10*time.Millisecond, "the change never queued behind the sign-in")
					commit()

					got := <-signedIn
					require.NoError(t, got.err)
					require.NoError(t, <-changed)
					require.NoError(t, tt.undo(fx.UserID))

					good, err := store.IsUserActiveInRole(ctx, fx.UserID, model.RoleDriver, got.at)
					require.NoError(t, err)
					assert.Equal(t, !tt.endsToken, good, "its token")
					if way.keeps {
						want := 1
						if tt.endsRefresh {
							want = 0
						}
						assert.Equal(t, want, storetest.CountRefreshRows(t, store, "aud-hash"), "its refresh token")
					}
				})
			}
		}
	}
}
