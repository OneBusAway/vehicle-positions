package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_CreateAndGetRefreshToken(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	expiresAt := time.Now().Add(time.Hour)
	_, hash := storetest.NewStoredRefreshToken(t, store, userID, expiresAt)

	stored, err := store.GetRefreshToken(ctx, hash)
	require.NoError(t, err)
	require.NotNil(t, stored)

	assert.NotZero(t, stored.ID)
	assert.Equal(t, userID, stored.UserID)
	assert.WithinDuration(t, expiresAt, stored.ExpiresAt, time.Second)
	assert.WithinDuration(t, time.Now(), stored.CreatedAt, time.Minute, "created_at defaults to NOW()")
	assert.Nil(t, stored.UsedAt, "a fresh token must read back as never used, not as the zero time")
}

func TestStore_GetRefreshToken_Unknown(t *testing.T) {
	store := storetest.New(t)

	token, err := NewRefreshTokenValue()
	require.NoError(t, err)

	stored, err := store.GetRefreshToken(context.Background(), HashRefreshToken(token))
	assert.ErrorIs(t, err, ErrRefreshTokenNotFound,
		"an unknown token must be distinguishable from a database failure")
	assert.Nil(t, stored)
}

func TestStore_RotateRefreshToken(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, oldHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	old, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)

	newToken, err := NewRefreshTokenValue()
	require.NoError(t, err)
	newHash := HashRefreshToken(newToken)
	newExpiry := time.Now().Add(time.Hour)

	_, rotated, err := store.RotateRefreshToken(ctx, old.ID, newHash, userID, newExpiry)
	require.NoError(t, err)
	assert.True(t, rotated)

	consumed, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)
	require.NotNil(t, consumed.UsedAt, "the rotated token must be marked used")
	assert.WithinDuration(t, time.Now(), *consumed.UsedAt, time.Minute)

	replacement, err := store.GetRefreshToken(ctx, newHash)
	require.NoError(t, err)
	assert.Nil(t, replacement.UsedAt)
	assert.Equal(t, userID, replacement.UserID)
	assert.WithinDuration(t, newExpiry, replacement.ExpiresAt, time.Second)
}

// TestStore_RotateRefreshToken_AlreadyUsed is the single-use guarantee: the
// second rotation of one token reports false and issues nothing.
func TestStore_RotateRefreshToken_AlreadyUsed(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, oldHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	old, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)

	first, err := NewRefreshTokenValue()
	require.NoError(t, err)
	_, rotated, err := store.RotateRefreshToken(ctx, old.ID, HashRefreshToken(first), userID, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.True(t, rotated)

	second, err := NewRefreshTokenValue()
	require.NoError(t, err)
	_, rotated, err = store.RotateRefreshToken(ctx, old.ID, HashRefreshToken(second), userID, time.Now().Add(time.Hour))
	require.NoError(t, err)
	assert.False(t, rotated, "a consumed token must not rotate twice")

	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, HashRefreshToken(second)),
		"the losing rotation must not leave a token behind")
}

// TestStore_RotateRefreshToken_RollsBackOnDuplicate verifies the rotation
// transaction is all-or-nothing: if the replacement cannot be inserted, the
// presented token stays usable rather than being burned for nothing.
func TestStore_RotateRefreshToken_RollsBackOnDuplicate(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, existingHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, oldHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	old, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)

	// Reusing a hash that is already stored violates the UNIQUE constraint.
	_, rotated, err := store.RotateRefreshToken(ctx, old.ID, existingHash, userID, time.Now().Add(time.Hour))
	require.Error(t, err, "a duplicate token_hash must fail the UNIQUE constraint")
	assert.False(t, rotated)

	unchanged, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)
	assert.Nil(t, unchanged.UsedAt,
		"the rolled-back rotation must leave the presented token unused")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, existingHash), "no partial row may be left behind")
}

// TestStore_RotateRefreshToken_DeletedUser covers a user deleted between the
// refresh handler reading the token and rotating it. The rotation must lose
// cleanly, as if a concurrent refresh had won, and mint nothing.
func TestStore_RotateRefreshToken_DeletedUser(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, oldHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	old, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)
	_, err = store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	require.NoError(t, err)

	newToken, err := NewRefreshTokenValue()
	require.NoError(t, err)
	_, rotated, err := store.RotateRefreshToken(ctx, old.ID, HashRefreshToken(newToken), userID, time.Now().Add(time.Hour))

	require.NoError(t, err)
	assert.False(t, rotated)
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, HashRefreshToken(newToken)))
}

func TestStore_CreateRefreshToken_DuplicateHashRejected(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, hash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))

	_, err := store.CreateRefreshToken(ctx, hash, storetest.CheckedUser(t, store, userID), time.Now().Add(time.Hour))
	require.Error(t, err, "the UNIQUE constraint must reject a repeated token_hash")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, hash), "the failed insert must leave no second row")
}

func TestStore_CreateRefreshToken_EmptyHashRejected(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.InsertRefreshTestUser(t, store)

	_, err := store.CreateRefreshToken(context.Background(), "", storetest.CheckedUser(t, store, userID), time.Now().Add(time.Hour))
	assert.Error(t, err, "the CHECK (token_hash != '') constraint must reject an empty hash")
}

func TestStore_CreateRefreshToken_UnknownUser(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	token, err := NewRefreshTokenValue()
	require.NoError(t, err)
	hash := HashRefreshToken(token)

	// -1 can never be a users.id (the column is a positive-only sequence).
	_, err = store.CreateRefreshToken(ctx, hash, &model.User{ID: -1}, time.Now().Add(time.Hour))
	require.ErrorIs(t, err, ErrAccountChangedMeanwhile, "an account deleted while it signed in")
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, hash), "the refused sign-in must leave no row behind")
}

func TestStore_DeleteRefreshTokensForUser(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	otherID := storetest.InsertRefreshTestUser(t, store)

	_, first := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, second := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, othersToken := storetest.NewStoredRefreshToken(t, store, otherID, time.Now().Add(time.Hour))

	require.NoError(t, store.DeleteRefreshTokensForUser(ctx, userID))

	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, first))
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, second), "every token for the user must go, not just one")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, othersToken), "another user's tokens must survive")

	assert.NoError(t, store.DeleteRefreshTokensForUser(ctx, userID),
		"deleting again must not error: logout has to be retryable")
}

// TestStore_DeleteRefreshTokensForUser_UnknownUser covers logout by a user
// deleted since their access token was issued: their tokens went with the
// row, so there is nothing to lock and nothing to revoke.
func TestStore_DeleteRefreshTokensForUser_UnknownUser(t *testing.T) {
	store := storetest.New(t)
	otherID := storetest.InsertRefreshTestUser(t, store)
	_, othersToken := storetest.NewStoredRefreshToken(t, store, otherID, time.Now().Add(time.Hour))

	assert.NoError(t, store.DeleteRefreshTokensForUser(context.Background(), -1))
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, othersToken), "no one else's tokens may be touched")
}

// TestStore_RefreshToken_ExpiredIsStillReadable pins the division of labour:
// the store reports what is stored, and the handler decides that an expired
// token is unusable. A store that hid expired rows would make an expired
// token indistinguishable from an unknown one in the logs.
func TestStore_RefreshToken_ExpiredIsStillReadable(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	expiredAt := time.Now().Add(-time.Hour)
	_, hash := storetest.NewStoredRefreshToken(t, store, userID, expiredAt)

	stored, err := store.GetRefreshToken(ctx, hash)
	require.NoError(t, err)
	assert.WithinDuration(t, expiredAt, stored.ExpiresAt, time.Second)
	assert.True(t, time.Now().After(stored.ExpiresAt))
}

func TestStore_RefreshTokens_CascadeOnUserDelete(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, hash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	require.Equal(t, 1, storetest.CountRefreshRows(t, store, hash))

	_, err := store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	require.NoError(t, err)

	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, hash),
		"ON DELETE CASCADE must remove the deleted user's refresh tokens")
}

// TestStore_RotateRefreshToken_ConcurrentRotationsIssueOneToken exercises the
// compare-and-set against a real database: many goroutines present the same
// token at once and exactly one may win. Without the used_at IS NULL guard on
// the UPDATE, several would.
func TestStore_RotateRefreshToken_ConcurrentRotationsIssueOneToken(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)

	_, oldHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	old, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)

	const attempts = 8
	results := make(chan bool, attempts)
	errs := make(chan error, attempts)
	for range attempts {
		token, err := NewRefreshTokenValue()
		require.NoError(t, err)
		go func(hash string) {
			_, rotated, err := store.RotateRefreshToken(ctx, old.ID, hash, userID, time.Now().Add(time.Hour))
			errs <- err
			results <- rotated
		}(HashRefreshToken(token))
	}

	winners := 0
	for range attempts {
		require.NoError(t, <-errs)
		if <-results {
			winners++
		}
	}
	assert.Equal(t, 1, winners, "exactly one concurrent rotation may consume the token")

	var issued int
	err = store.Pool().QueryRow(ctx,
		"SELECT COUNT(*) FROM refresh_tokens WHERE user_id = $1", userID).Scan(&issued)
	require.NoError(t, err)
	assert.Equal(t, 2, issued, "the original token plus exactly one replacement")
}

// revokeDuringRotation runs revoke while a rotation of userID's token is
// stopped partway through, after it has marked the old token used and while
// its insert is waiting. That is the window issue #117 describes, held open
// on purpose rather than hit by luck.
//
// The rotation is parked on a uniqueness conflict: blocker holds an
// uncommitted row, owned by another user, with the replacement's token_hash,
// so the rotation's insert waits for blocker to finish. Only once revoke is
// itself seen waiting behind the rotation does blocker roll back and let
// both run to completion. Without a shared lock, the revoker's DELETE takes
// its snapshot while the replacement is still uncommitted, never sees it, and
// the replacement survives.
func revokeDuringRotation(t *testing.T, store *Store, userID int64, revoke func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, oldHash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	old, err := store.GetRefreshToken(ctx, oldHash)
	require.NoError(t, err)
	newToken, err := NewRefreshTokenValue()
	require.NoError(t, err)
	newHash := HashRefreshToken(newToken)

	blocker, err := store.Pool().Begin(ctx)
	require.NoError(t, err)
	defer blocker.Rollback(context.Background())
	_, err = blocker.Exec(ctx,
		"INSERT INTO refresh_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)",
		newHash, storetest.InsertRefreshTestUser(t, store), time.Now().Add(time.Hour))
	require.NoError(t, err)
	var blockerPID int
	require.NoError(t, blocker.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&blockerPID))

	// waitingOnBlocker reports whether some backend is blocked depth hops
	// away from blocker: 1 is the rotation, 2 is whatever waits behind it. It
	// polls through the pool, not blocker, because pg_stat_activity is
	// snapshotted once per transaction and blocker's would never update.
	waitingOnBlocker := func(depth int) func() bool {
		query := "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))"
		if depth == 2 {
			query = `SELECT EXISTS (
				SELECT 1 FROM pg_stat_activity waiter, unnest(pg_blocking_pids(waiter.pid)) AS holder(pid)
				WHERE $1 = ANY(pg_blocking_pids(holder.pid)))`
		}
		return func() bool {
			var waiting bool
			err := store.Pool().QueryRow(ctx, query, blockerPID).Scan(&waiting)
			return err == nil && waiting
		}
	}

	type rotation struct {
		rotated bool
		err     error
	}
	rotated := make(chan rotation, 1)
	go func() {
		_, ok, err := store.RotateRefreshToken(ctx, old.ID, newHash, userID, time.Now().Add(time.Hour))
		rotated <- rotation{ok, err}
	}()
	require.Eventually(t, waitingOnBlocker(1), 5*time.Second, 10*time.Millisecond,
		"the rotation never reached its insert")

	revoked := make(chan error, 1)
	go func() { revoked <- revoke(ctx) }()
	require.Eventually(t, waitingOnBlocker(2), 5*time.Second, 10*time.Millisecond,
		"the revocation never queued behind the open rotation")

	require.NoError(t, blocker.Rollback(ctx))

	r := <-rotated
	require.NoError(t, r.err)
	require.True(t, r.rotated, "the rotation started first, so it must win and commit")
	require.NoError(t, <-revoked)

	assert.Equal(t, 0, storetest.CountUserRefreshRows(t, store, userID),
		"the replacement minted while the revocation ran must not survive it")
}

// TestStore_PasswordResetBeatsAConcurrentRotation is issue #117: a password
// reset that lands while a stolen token is mid-rotation must still end that
// token's line, or the thief keeps rotating after the admin was told the
// account is secured.
func TestStore_PasswordResetBeatsAConcurrentRotation(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.InsertRefreshTestUser(t, store)

	revokeDuringRotation(t, store, userID, func(ctx context.Context) error {
		return store.SetUserPasswordAndRevokeSessions(ctx, userID, "newpassword123")
	})

	hash := storedPasswordHash(t, store, userID)
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("newpassword123")))
}

func TestStore_DeactivationBeatsAConcurrentRotation(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.InsertRefreshTestUser(t, store)

	revokeDuringRotation(t, store, userID, func(ctx context.Context) error {
		return store.SetUserActiveAndRevokeSessions(ctx, userID, false)
	})

	user, err := store.GetUser(context.Background(), userID)
	require.NoError(t, err)
	assert.False(t, user.Active)
}

// TestStore_LogoutBeatsAConcurrentRotation covers logout. Unlike a password
// reset it writes nothing to the users row before its DELETE, so LockUser is
// the only statement that makes it wait for the rotation to commit. Waiting
// inside the DELETE itself is too late: its snapshot is already taken.
func TestStore_LogoutBeatsAConcurrentRotation(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.InsertRefreshTestUser(t, store)

	revokeDuringRotation(t, store, userID, func(ctx context.Context) error {
		return store.DeleteRefreshTokensForUser(ctx, userID)
	})
}

// refuseRefreshTokenDeletes makes deleting any of userID's refresh tokens
// fail until the test ends, so a revocation can be made to fail after its
// transaction has already written the users row.
func refuseRefreshTokenDeletes(t *testing.T, store *Store, userID int64) {
	t.Helper()
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, `
		CREATE OR REPLACE FUNCTION test_refuse_refresh_token_delete() RETURNS trigger AS $$
		BEGIN
			IF OLD.user_id = TG_ARGV[0]::bigint THEN
				RAISE EXCEPTION 'refresh token delete refused by test';
			END IF;
			RETURN OLD;
		END;
		$$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	// Trigger arguments are literals, so the id cannot be a bind parameter.
	_, err = store.Pool().Exec(ctx, fmt.Sprintf(`
		CREATE OR REPLACE TRIGGER test_refuse_refresh_token_delete
		BEFORE DELETE ON refresh_tokens
		FOR EACH ROW EXECUTE FUNCTION test_refuse_refresh_token_delete('%d')`, userID))
	require.NoError(t, err)

	t.Cleanup(func() {
		_, err := store.Pool().Exec(context.Background(),
			"DROP TRIGGER IF EXISTS test_refuse_refresh_token_delete ON refresh_tokens")
		require.NoError(t, err)
		_, err = store.Pool().Exec(context.Background(),
			"DROP FUNCTION IF EXISTS test_refuse_refresh_token_delete()")
		require.NoError(t, err)
	})
}

// createPasswordTestUser creates a user through the store, so the stored hash
// is a real bcrypt of password.
func createPasswordTestUser(t *testing.T, store *Store, password string) *UserResponse {
	t.Helper()
	email := storetest.UniqueEmail(t)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })
	u, err := store.CreateUser(context.Background(), "Password Test User", email, password, "driver")
	require.NoError(t, err)
	return u
}

// storedPasswordHash reads a user's password_hash straight from the table.
func storedPasswordHash(t *testing.T, store *Store, userID int64) string {
	t.Helper()
	var hash string
	err := store.Pool().QueryRow(context.Background(),
		"SELECT password_hash FROM users WHERE id = $1", userID).Scan(&hash)
	require.NoError(t, err)
	return hash
}

func TestStore_SetUserPasswordAndRevokeSessions(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	u := createPasswordTestUser(t, store, "originalpass")
	otherID := storetest.InsertRefreshTestUser(t, store)

	_, first := storetest.NewStoredRefreshToken(t, store, u.ID, time.Now().Add(time.Hour))
	_, second := storetest.NewStoredRefreshToken(t, store, u.ID, time.Now().Add(time.Hour))
	_, othersToken := storetest.NewStoredRefreshToken(t, store, otherID, time.Now().Add(time.Hour))

	require.NoError(t, store.SetUserPasswordAndRevokeSessions(ctx, u.ID, "newpassword123"))

	hash := storedPasswordHash(t, store, u.ID)
	assert.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("newpassword123")))
	assert.Error(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("originalpass")))
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, first))
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, second), "every token for the user must go, not just one")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, othersToken), "another user's tokens must survive")
}

func TestStore_SetUserPasswordAndRevokeSessions_UnknownUser(t *testing.T) {
	store := storetest.New(t)
	otherID := storetest.InsertRefreshTestUser(t, store)
	_, othersToken := storetest.NewStoredRefreshToken(t, store, otherID, time.Now().Add(time.Hour))

	// -1 can never be a users.id (the column is a positive-only sequence).
	err := store.SetUserPasswordAndRevokeSessions(context.Background(), -1, "newpassword123")

	assert.ErrorIs(t, err, ErrUserNotFound)
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, othersToken), "no one else's tokens may be touched")
}

// TestStore_SetUserPasswordAndRevokeSessions_RollsBackOnRevokeFailure is the
// atomicity half of issue #117. When the revocation fails, the password must
// still be the old one: a changed password with live sessions is exactly the
// state an admin cannot see and must never be left in.
func TestStore_SetUserPasswordAndRevokeSessions_RollsBackOnRevokeFailure(t *testing.T) {
	store := storetest.New(t)
	u := createPasswordTestUser(t, store, "originalpass")
	_, token := storetest.NewStoredRefreshToken(t, store, u.ID, time.Now().Add(time.Hour))
	before := storedPasswordHash(t, store, u.ID)
	refuseRefreshTokenDeletes(t, store, u.ID)

	err := store.SetUserPasswordAndRevokeSessions(context.Background(), u.ID, "newpassword123")
	require.Error(t, err)

	assert.Equal(t, before, storedPasswordHash(t, store, u.ID), "the password must be unchanged")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, token))
}

func TestStore_SetUserActiveAndRevokeSessions_Deactivate(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	otherID := storetest.InsertRefreshTestUser(t, store)

	_, first := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, second := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, othersToken := storetest.NewStoredRefreshToken(t, store, otherID, time.Now().Add(time.Hour))

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, userID, false))

	user, err := store.GetUser(ctx, userID)
	require.NoError(t, err)
	assert.False(t, user.Active)
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, first))
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, second))
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, othersToken), "another user's tokens must survive")
}

// TestStore_SetUserActiveAndRevokeSessions_Reactivate pins the asymmetry:
// only deactivation revokes, so the way back up leaves tokens alone.
func TestStore_SetUserActiveAndRevokeSessions_Reactivate(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	_, token := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, err := store.Pool().Exec(ctx, "UPDATE users SET active = false WHERE id = $1", userID)
	require.NoError(t, err)

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, userID, true))

	user, err := store.GetUser(ctx, userID)
	require.NoError(t, err)
	assert.True(t, user.Active)
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, token), "reactivation must not clear refresh tokens")
}

func TestStore_SetUserActiveAndRevokeSessions_UnknownUser(t *testing.T) {
	store := storetest.New(t)
	for _, active := range []bool{false, true} {
		err := store.SetUserActiveAndRevokeSessions(context.Background(), -1, active)
		assert.ErrorIs(t, err, ErrUserNotFound, "active=%v", active)
	}
}

func TestStore_SetUserActiveAndRevokeSessions_RollsBackOnRevokeFailure(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	_, token := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	refuseRefreshTokenDeletes(t, store, userID)

	require.Error(t, store.SetUserActiveAndRevokeSessions(ctx, userID, false))

	user, err := store.GetUser(ctx, userID)
	require.NoError(t, err)
	assert.True(t, user.Active, "the user must still be active")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, token))
}

// markRefreshTokenUsed consumes a stored token without the replacement row
// RotateRefreshToken would add, so prune tests control exactly what is stored.
func markRefreshTokenUsed(t *testing.T, store *Store, tokenHash string, usedAt time.Time) {
	t.Helper()
	tag, err := store.Pool().Exec(context.Background(),
		"UPDATE refresh_tokens SET used_at = $1 WHERE token_hash = $2", usedAt, tokenHash)
	require.NoError(t, err)
	require.Equal(t, int64(1), tag.RowsAffected(), "the token to mark used must exist")
}

func TestStore_PruneExpiredRefreshTokens_DeletesExpired(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	userID := storetest.InsertRefreshTestUser(t, store)

	// The common case: a token consumed by rotation and later left to expire.
	now := time.Now()
	_, expired := storetest.NewStoredRefreshToken(t, store, userID, now.Add(-time.Hour))
	markRefreshTokenUsed(t, store, expired, now.Add(-2*time.Hour))
	_, live := storetest.NewStoredRefreshToken(t, store, userID, now.Add(time.Hour))

	deleted, err := store.PruneExpiredRefreshTokens(ctx, now)
	require.NoError(t, err)

	assert.Equal(t, int64(1), deleted)
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, expired), "an expired token must be removed")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, live), "a token that can still be refreshed must survive")
}

// TestStore_PruneExpiredRefreshTokens_DeletesExpiredEvenIfUnused pins that the
// predicate does not hinge on used_at: the refresh handler rejects an expired
// token whether or not it was ever used, so both rows are equally dead.
func TestStore_PruneExpiredRefreshTokens_DeletesExpiredEvenIfUnused(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	userID := storetest.InsertRefreshTestUser(t, store)

	now := time.Now()
	_, expired := storetest.NewStoredRefreshToken(t, store, userID, now.Add(-time.Hour))

	deleted, err := store.PruneExpiredRefreshTokens(ctx, now)
	require.NoError(t, err)

	assert.Equal(t, int64(1), deleted)
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, expired), "an expired token must go even if it was never used")
}

// TestStore_PruneExpiredRefreshTokens_KeepsUsedButUnexpired guards reuse
// detection. A consumed token that has not yet expired is the row the refresh
// handler reads to tell a replayed token ("already used") from a guessed one
// ("unknown"). A predicate that also swept used rows would turn every replay
// into an unknown token, and the revocation a replay triggers would never
// run.
func TestStore_PruneExpiredRefreshTokens_KeepsUsedButUnexpired(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	userID := storetest.InsertRefreshTestUser(t, store)

	now := time.Now()
	_, consumed := storetest.NewStoredRefreshToken(t, store, userID, now.Add(time.Hour))
	markRefreshTokenUsed(t, store, consumed, now.Add(-time.Minute))
	// An expired row in the same pass proves the delete ran, so the survivor
	// is not explained by a prune that matched nothing.
	_, expired := storetest.NewStoredRefreshToken(t, store, userID, now.Add(-time.Hour))

	deleted, err := store.PruneExpiredRefreshTokens(ctx, now)
	require.NoError(t, err)
	assert.Equal(t, int64(1), deleted)
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, expired))

	stored, err := store.GetRefreshToken(ctx, consumed)
	require.NoError(t, err, "a consumed but unexpired token must still be stored")
	assert.NotNil(t, stored.UsedAt, "it must still read as used, or a replay would look like an unknown token")
}

func TestStore_PruneExpiredRefreshTokens_NoRowsIsNotAnError(t *testing.T) {
	store := storetest.New(t)
	storetest.ClearRefreshTokens(t, store)

	deleted, err := store.PruneExpiredRefreshTokens(context.Background(), time.Now())

	require.NoError(t, err)
	assert.Equal(t, int64(0), deleted)
}

func TestStore_PruneExpiredRefreshTokens_OtherUsersUntouched(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	staleUser := storetest.InsertRefreshTestUser(t, store)
	activeUser := storetest.InsertRefreshTestUser(t, store)

	now := time.Now()
	_, staleFirst := storetest.NewStoredRefreshToken(t, store, staleUser, now.Add(-time.Hour))
	_, staleSecond := storetest.NewStoredRefreshToken(t, store, staleUser, now.Add(-48*time.Hour))
	_, activeFirst := storetest.NewStoredRefreshToken(t, store, activeUser, now.Add(time.Hour))
	_, activeSecond := storetest.NewStoredRefreshToken(t, store, activeUser, now.Add(168*time.Hour))

	deleted, err := store.PruneExpiredRefreshTokens(ctx, now)
	require.NoError(t, err)

	assert.Equal(t, int64(2), deleted)
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, staleFirst))
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, staleSecond))
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, activeFirst), "another user's live tokens must survive")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, activeSecond))
}

// TestStore_PruneExpiredRefreshTokens_BoundaryExact pins the strict predicate.
// A token at exactly the cutoff is already rejected by the handler, so keeping
// it until the next pass is harmless; nothing after the cutoff may be touched.
func TestStore_PruneExpiredRefreshTokens_BoundaryExact(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	userID := storetest.InsertRefreshTestUser(t, store)

	// Postgres stores timestamptz at microsecond precision, so truncating here
	// keeps the boundary row exactly equal to the cutoff after the round trip.
	cutoff := time.Now().Truncate(time.Microsecond)
	_, before := storetest.NewStoredRefreshToken(t, store, userID, cutoff.Add(-time.Microsecond))
	_, at := storetest.NewStoredRefreshToken(t, store, userID, cutoff)
	_, after := storetest.NewStoredRefreshToken(t, store, userID, cutoff.Add(time.Microsecond))

	deleted, err := store.PruneExpiredRefreshTokens(ctx, cutoff)
	require.NoError(t, err)

	assert.Equal(t, int64(1), deleted, "the predicate is < cutoff, so only the earlier row goes")
	assert.Equal(t, 0, storetest.CountRefreshRows(t, store, before))
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, at), "the row exactly at the cutoff is kept")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, after), "a row expiring after the cutoff must never be touched")
}

// TestStore_RefreshTokensExpiryIndexExists guards the index the pruner relies
// on. The prune tests above pass without it, since a sequential scan deletes
// the same rows, so only this test notices the migration going missing.
func TestStore_RefreshTokensExpiryIndexExists(t *testing.T) {
	store := storetest.New(t)

	var indexDef string
	err := store.Pool().QueryRow(context.Background(),
		`SELECT indexdef FROM pg_indexes
		 WHERE schemaname = current_schema() AND tablename = 'refresh_tokens' AND indexname = 'idx_refresh_tokens_expires_at'`,
	).Scan(&indexDef)
	require.NoError(t, err, "migrations must create idx_refresh_tokens_expires_at on refresh_tokens")
	assert.Contains(t, indexDef, "USING btree (expires_at)")
}

// TestStore_RotateRefreshToken_ByTheStoresClock: a refresh counts as done at the
// time the store's clock gives, the one every change that ends sign-ins stamps.
func TestStore_RotateRefreshToken_ByTheStoresClock(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	_, hash := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	token, err := store.GetRefreshToken(ctx, hash)
	require.NoError(t, err)
	at := time.Now().Add(-37 * time.Minute)
	store.SetClock(func() time.Time { return at })

	_, next := newRefreshHash(t)
	rotatedAt, rotated, err := store.RotateRefreshToken(ctx, token.ID, next, userID, time.Now().Add(time.Hour))

	require.NoError(t, err)
	require.True(t, rotated)
	assert.True(t, rotatedAt.Equal(at), "rotated at %s, not %s", rotatedAt, at)
}
