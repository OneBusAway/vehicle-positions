package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

func TestStore_RevokeToken_EmptyJtiRejected(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRevocationTestUser(t, store)

	err := store.RevokeToken(ctx, "", userID, time.Now().Add(24*time.Hour))
	assert.Error(t, err, "the CHECK (jti != '') constraint must reject an empty jti")
}

func TestStore_IsUserActiveInRole(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	user, err := store.CreateUser(ctx, "Active Check", "active-check@test.com", "$2a$10$dummyhash000000000000000000000000000000000000000000", "driver")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.DeleteUser(context.Background(), user.ID) })

	active, err := store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, time.Now())
	require.NoError(t, err)
	assert.True(t, active)

	active, err = store.IsUserActiveInRole(ctx, user.ID, model.RoleAdmin, time.Now())
	require.NoError(t, err)
	assert.False(t, active, "a role the user does not hold")

	_, err = store.Pool().Exec(ctx, "UPDATE users SET active = false WHERE id = $1", user.ID)
	require.NoError(t, err)
	active, err = store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, time.Now())
	require.NoError(t, err)
	assert.False(t, active, "deactivated")

	require.NoError(t, store.DeleteUser(ctx, user.ID))
	active, err = store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, time.Now())
	require.NoError(t, err)
	assert.False(t, active, "deleted")
}

// sessionsValidAfter reads the user's sessions_valid_after, nil while nothing
// has ended their tokens.
func sessionsValidAfter(t *testing.T, store *Store, userID int64) *time.Time {
	t.Helper()
	var at *time.Time
	require.NoError(t, store.Pool().QueryRow(context.Background(),
		"SELECT sessions_valid_after FROM users WHERE id = $1", userID).Scan(&at))
	return at
}

// TestStore_SessionsValidAfter pins what moves sessions_valid_after, and how
// IsUserActiveInRole compares a token's issue time with it.
func TestStore_SessionsValidAfter(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	email := storetest.UniqueEmail(t)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Sessions Valid After", email, "password123", model.RoleDriver)
	require.NoError(t, err)
	require.Nil(t, sessionsValidAfter(t, store, user.ID), "nothing has ended a new user's tokens")

	_, err = store.UpdateUser(ctx, user.ID, "Renamed Driver", email, model.RoleDriver)
	require.NoError(t, err)
	assert.Nil(t, sessionsValidAfter(t, store, user.ID), "an edit that keeps the role must not end the user's tokens")

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	deactivatedAt := sessionsValidAfter(t, store, user.ID)
	require.NotNil(t, deactivatedAt, "deactivation ends the user's tokens")

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, true))
	reactivated := sessionsValidAfter(t, store, user.ID)
	require.NotNil(t, reactivated)
	assert.True(t, reactivated.Equal(*deactivatedAt), "reactivation must leave it where deactivation put it")

	for _, tc := range []struct {
		name     string
		issuedAt time.Time
		want     bool
	}{
		{"issued a second before the deactivation", deactivatedAt.Add(-time.Second), false},
		{"issued at the instant of the deactivation", *deactivatedAt, false},
		{"issued a second after the deactivation", deactivatedAt.Add(time.Second), true},
	} {
		ok, err := store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, tc.issuedAt)
		require.NoError(t, err)
		assert.Equal(t, tc.want, ok, tc.name)
	}

	_, err = store.UpdateUser(ctx, user.ID, "Renamed Driver", email, model.RoleAdmin)
	require.NoError(t, err)
	promotedAt := sessionsValidAfter(t, store, user.ID)
	require.NotNil(t, promotedAt)
	assert.True(t, promotedAt.After(*deactivatedAt), "a role change ends the tokens issued before it")
}

// TestStore_PruneExpiredRevocations: only the revocations whose token expired
// before the cutoff go, whoever signed out, and whether or not the account is
// still there.
func TestStore_PruneExpiredRevocations(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM revoked_tokens")
	require.NoError(t, err)
	userID, deletedID := storetest.InsertRevocationTestUser(t, store), storetest.InsertRevocationTestUser(t, store)

	// Postgres keeps microseconds, so a cutoff with more would fall after the row
	// that is meant to be at it.
	cutoff := time.Now().Truncate(time.Microsecond)
	revoke := func(id int64, expiresAt time.Time) string {
		t.Helper()
		jti := storetest.UniqueJTI(t)
		require.NoError(t, store.RevokeToken(ctx, jti, id, expiresAt))
		return jti
	}
	longPast, before := revoke(userID, cutoff.Add(-30*24*time.Hour)), revoke(userID, cutoff.Add(-time.Microsecond))
	at, after := revoke(userID, cutoff), revoke(userID, cutoff.Add(time.Microsecond))
	orphan, liveOrphan := revoke(deletedID, cutoff.Add(-time.Hour)), revoke(deletedID, cutoff.Add(time.Hour))
	_, err = store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", deletedID)
	require.NoError(t, err)

	deleted, err := store.PruneExpiredRevocations(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(3), deleted)
	for _, jti := range []string{longPast, before, orphan} {
		assert.Zero(t, storetest.CountRevocationRows(t, store, jti))
	}
	for _, jti := range []string{at, after, liveOrphan} {
		revoked, err := store.IsTokenRevoked(ctx, jti)
		require.NoError(t, err)
		assert.True(t, revoked, "a revocation that may still be needed")
	}

	deleted, err = store.PruneExpiredRevocations(ctx, cutoff)
	require.NoError(t, err)
	assert.Zero(t, deleted, "nothing left to delete is not an error")
}

// TestStore_SessionsEndByTheStoresClock: a deactivation and a role change end
// the account's sign-ins at the time the store's clock gives, the one tokens are
// issued by, not the database's. They never move that end earlier.
func TestStore_SessionsEndByTheStoresClock(t *testing.T) {
	store := storetest.New(t)
	ctx := storetest.AsTestAdmin()
	email := storetest.UniqueEmail(t)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Store Clock", email, "password123", model.RoleDriver)
	require.NoError(t, err)
	// Far off the database's clock, and in microseconds, as Postgres keeps it.
	at := time.Now().Add(37 * time.Minute).Truncate(time.Microsecond)
	store.SetClock(func() time.Time { return at })
	t.Cleanup(func() { store.SetClock(nil) })
	ended := func() time.Time {
		t.Helper()
		got := sessionsValidAfter(t, store, user.ID)
		require.NotNil(t, got)
		return *got
	}

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	assert.True(t, ended().Equal(at), "deactivated at %s, not %s", ended(), at)
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, true))

	at = at.Add(time.Second)
	_, err = store.UpdateUser(ctx, user.ID, "Store Clock", email, model.RoleAdmin)
	require.NoError(t, err)
	assert.True(t, ended().Equal(at), "role changed at %s, not %s", ended(), at)

	latest := at
	at = at.Add(-time.Hour)
	_, err = store.UpdateUser(ctx, user.ID, "Store Clock", email, model.RoleDriver)
	require.NoError(t, err)
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	assert.True(t, ended().Equal(latest), "a clock set back must not end sign-ins earlier: %s", ended())
}
