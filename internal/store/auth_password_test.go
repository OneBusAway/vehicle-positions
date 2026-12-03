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

// TestStore_ChangeOwnPassword_Refuses: a change the account's current state
// does not allow leaves the password and every token as they were.
func TestStore_ChangeOwnPassword_Refuses(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	_, checked, err := store.GetUserCredentials(ctx, userID)
	require.NoError(t, err)
	_, live := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, expired := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(-time.Minute))
	_, spent := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	token, err := store.GetRefreshToken(ctx, spent)
	require.NoError(t, err)
	_, next := newRefreshHash(t)
	_, rotated, err := store.RotateRefreshToken(ctx, token.ID, next, userID, time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.True(t, rotated)
	_, others := storetest.NewStoredRefreshToken(t, store, storetest.InsertRefreshTestUser(t, store), time.Now().Add(time.Hour))

	tests := []struct {
		name   string
		change PasswordChange
		want   error
	}{
		{"an unknown account", PasswordChange{UserID: -1, CheckedHash: checked, KeepTokenHash: live}, ErrUserNotFound},
		{"a password changed since it was checked", PasswordChange{UserID: userID, CheckedHash: "another", KeepTokenHash: live}, ErrPasswordChangedMeanwhile},
		{"an unknown token", PasswordChange{UserID: userID, CheckedHash: checked, KeepTokenHash: "nothing"}, ErrRefreshTokenNotFound},
		{"another account's token", PasswordChange{UserID: userID, CheckedHash: checked, KeepTokenHash: others}, ErrRefreshTokenNotFound},
		{"an expired token", PasswordChange{UserID: userID, CheckedHash: checked, KeepTokenHash: expired}, ErrRefreshTokenNotFound},
		{"a spent token", PasswordChange{UserID: userID, CheckedHash: checked, KeepTokenHash: spent}, ErrRefreshTokenNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.change.NewPassword = "new password"
			assert.ErrorIs(t, store.ChangeOwnPassword(ctx, tt.change), tt.want)
			_, hash, err := store.GetUserCredentials(ctx, userID)
			require.NoError(t, err)
			assert.Equal(t, checked, hash)
			assert.Equal(t, 4, storetest.CountUserRefreshRows(t, store, userID))
			assert.Equal(t, 1, storetest.CountRefreshRows(t, store, live))
		})
	}
	_, _, err = store.GetUserCredentials(ctx, -1)
	assert.ErrorIs(t, err, ErrUserNotFound)
}

// TestStore_ChangeOwnPassword_KeepsALaterEnd: an end set for later than the
// change, as by a clock that ran ahead, is not brought forward, which would
// make tokens it ended good again.
func TestStore_ChangeOwnPassword_KeepsALaterEnd(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	_, checked, err := store.GetUserCredentials(ctx, userID)
	require.NoError(t, err)
	_, live := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	later := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	_, err = store.Pool().Exec(ctx, `UPDATE users SET sessions_valid_after = $2 WHERE id = $1`, userID, later)
	require.NoError(t, err)

	require.NoError(t, store.ChangeOwnPassword(ctx, PasswordChange{UserID: userID, CheckedHash: checked, NewPassword: "new password", KeepTokenHash: live}))
	var end time.Time
	require.NoError(t, store.Pool().QueryRow(ctx, `SELECT sessions_valid_after FROM users WHERE id = $1`, userID).Scan(&end))
	assert.True(t, later.Equal(end), "%s, not %s", later, end)
}

// TestStore_ChangeOwnPassword_OrdersRefreshes: a refresh's access token counts
// as issued under the user lock, whenever it is made. A change ends the one of a
// refresh that came before it, and not the one of a refresh after it, which
// waited for it.
func TestStore_ChangeOwnPassword_OrdersRefreshes(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRefreshTestUser(t, store)
	_, checked, err := store.GetUserCredentials(ctx, userID)
	require.NoError(t, err)
	_, live := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	_, other := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(time.Hour))
	refresh := func(hash string) time.Time {
		t.Helper()
		token, err := store.GetRefreshToken(ctx, hash)
		require.NoError(t, err)
		_, next := newRefreshHash(t)
		at, rotated, err := store.RotateRefreshToken(ctx, token.ID, next, userID, time.Now().Add(time.Hour))
		require.NoError(t, err)
		require.True(t, rotated)
		return at
	}
	good := func(issuedAt time.Time) bool {
		t.Helper()
		ok, err := store.IsUserActiveInRole(ctx, userID, model.RoleDriver, issuedAt)
		require.NoError(t, err)
		return ok
	}

	before := refresh(other)
	require.True(t, good(before))
	require.NoError(t, store.ChangeOwnPassword(ctx, PasswordChange{UserID: userID, CheckedHash: checked, NewPassword: "new password", KeepTokenHash: live}))
	assert.False(t, good(before), "a refresh before the change, however late its token is made")
	assert.True(t, good(refresh(live)), "a refresh after it")
}

// newRefreshHash is a refresh token that is not stored, and its hash.
func newRefreshHash(t *testing.T) (string, string) {
	t.Helper()
	token, err := NewRefreshTokenValue()
	require.NoError(t, err)
	return token, HashRefreshToken(token)
}
