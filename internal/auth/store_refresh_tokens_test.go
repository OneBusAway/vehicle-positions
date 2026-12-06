package auth_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRefresh_ReplayRevokesEveryToken drives the refresh handler against the
// real store: rotate A to B, replay A, and find no refresh token left for the
// user, including one from a separate login. Another user's token must
// survive, so the revocation is scoped to the replayed token's owner.
func TestRefresh_ReplayRevokesEveryToken(t *testing.T) {
	store := storetest.New(t)
	userID := storetest.InsertRefreshTestUser(t, store)
	otherUserID := storetest.InsertRefreshTestUser(t, store)
	original, _ := storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(auth.DefaultRefreshTokenTTL))
	storetest.NewStoredRefreshToken(t, store, userID, time.Now().Add(auth.DefaultRefreshTokenTTL))
	_, otherUsersHash := storetest.NewStoredRefreshToken(t, store, otherUserID, time.Now().Add(auth.DefaultRefreshTokenTTL))
	handler := auth.HandleRefreshToken(store, authtest.TestSecret, authtest.TestTTLs, nil, false)

	first := authtest.PostRefresh(handler, original)
	require.Equal(t, http.StatusOK, first.Code)
	replacement := authtest.DecodeTokens(t, first).RefreshToken
	require.Equal(t, 3, storetest.CountUserRefreshRows(t, store, userID),
		"the used original, its replacement, and the second login's token")

	replay := authtest.PostRefresh(handler, original)
	assert.Equal(t, http.StatusUnauthorized, replay.Code)
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, replay))
	assert.Equal(t, 0, storetest.CountUserRefreshRows(t, store, userID), "a replay must revoke every refresh token the user holds")
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, otherUsersHash), "another user's token must survive")

	assert.Equal(t, http.StatusUnauthorized, authtest.PostRefresh(handler, replacement).Code)
}
