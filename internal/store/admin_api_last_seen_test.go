package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/store/db"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
)

// TestStore_UsersCarryLastSeen: every read of a user, and the user an edit
// returns, carries last_seen_at in UTC, nil until the user signs in.
func TestStore_UsersCarryLastSeen(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	const email = "api-last-seen@example.com"
	storetest.CleanupTestUsers(t, store, email)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })

	created, err := store.CreateUser(ctx, "API Last Seen", email, "securepass", "driver")
	require.NoError(t, err)
	assert.Nil(t, created.LastSeenAt)
	listed := func() UserResponse {
		t.Helper()
		users, err := store.ListUsers(ctx)
		require.NoError(t, err)
		for _, u := range users {
			if u.ID == created.ID {
				return u
			}
		}
		require.FailNow(t, "user not listed")
		return UserResponse{}
	}
	got, err := store.GetUser(ctx, created.ID)
	require.NoError(t, err)
	assert.Nil(t, got.LastSeenAt, "never signed in")
	assert.Nil(t, listed().LastSeenAt)

	require.NoError(t, store.UpdateUserLastSeen(ctx, created.ID))
	got, err = store.GetUser(ctx, created.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LastSeenAt)
	assert.WithinDuration(t, time.Now(), *got.LastSeenAt, time.Minute)
	assert.Equal(t, time.UTC, got.LastSeenAt.Location())
	require.NotNil(t, listed().LastSeenAt)
	assert.True(t, listed().LastSeenAt.Equal(*got.LastSeenAt))
	page, err := store.ListUsersPage(ctx, UserFilter{Q: email, Limit: 10})
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.NotNil(t, page[0].LastSeenAt)
	assert.Equal(t, time.UTC, page[0].LastSeenAt.Location())

	edited, err := store.UpdateUser(ctx, created.ID, "Renamed", email, "driver")
	require.NoError(t, err)
	require.NotNil(t, edited.LastSeenAt, "an edit returns the user as it is, last seen included")
	assert.True(t, edited.LastSeenAt.Equal(*got.LastSeenAt))
}

// TestStore_LastSeenTwiceInOneTransaction: NOW() is the same all through a
// transaction, so a second stamp in it would write the value already there,
// and the trigger, which skips only a change to last_seen_at, would move
// updated_at. The second stamp changes nothing instead. An edit still moves
// updated_at.
func TestStore_LastSeenTwiceInOneTransaction(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	const email = "last-seen-twice@example.com"
	storetest.CleanupTestUsers(t, store, email)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })

	created, err := store.CreateUser(ctx, "Twice", email, "securepass", "driver")
	require.NoError(t, err)
	updatedAt := func() time.Time {
		t.Helper()
		u, err := store.GetUser(ctx, created.ID)
		require.NoError(t, err)
		return u.UpdatedAt
	}
	before := updatedAt()

	tx, err := store.Pool().Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)
	require.NoError(t, q.UpdateUserLastSeen(ctx, created.ID))
	require.NoError(t, q.UpdateUserLastSeen(ctx, created.ID))
	require.NoError(t, tx.Commit(ctx))
	assert.True(t, updatedAt().Equal(before), "signing in twice in one transaction is still not an edit")

	_, err = store.UpdateUser(ctx, created.ID, "Edited", email, "driver")
	require.NoError(t, err)
	assert.True(t, updatedAt().After(before), "an edit still moves updated_at")
}
