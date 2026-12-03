package auth_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleLogin_RecordsLastSeen(t *testing.T) {
	t.Run("a successful sign-in", func(t *testing.T) {
		store := loginTestUser()
		w := authtest.PostLogin(auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false), "driver@test.com", "password")
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, []int64{1}, store.Seen)
	})

	for _, tc := range []struct {
		name     string
		store    func() *authtest.MockUserStore
		password string
	}{
		{"a wrong password", loginTestUser, "nope"},
		{"an unknown email", func() *authtest.MockUserStore { return &authtest.MockUserStore{Err: store.ErrUserNotFound} }, "password"},
		{"a deactivated user", func() *authtest.MockUserStore { s := loginTestUser(); s.User.Active = false; return s }, "password"},
	} {
		t.Run(tc.name+" is not recorded", func(t *testing.T) {
			store := tc.store()
			w := authtest.PostLogin(auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false), "driver@test.com", tc.password)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Empty(t, store.Seen)
		})
	}

	t.Run("a rate-limited attempt is not recorded", func(t *testing.T) {
		store := loginTestUser()
		limiter := auth.NewLoginRateLimiter()
		defer limiter.Stop()
		handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, limiter, false)
		for range auth.LoginEmailLimit {
			require.Equal(t, http.StatusUnauthorized, authtest.PostLogin(handler, "driver@test.com", "nope").Code)
		}
		require.Equal(t, http.StatusTooManyRequests, authtest.PostLogin(handler, "driver@test.com", "password").Code)
		assert.Empty(t, store.Seen)
	})

	t.Run("a sign-in that fails to issue its refresh token is not recorded", func(t *testing.T) {
		store := loginTestUser()
		tokens := authtest.NewFakeRefreshTokens()
		tokens.CreateErr = errors.New("database is down")
		w := authtest.PostLogin(auth.HandleLogin(store, tokens, noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false), "driver@test.com", "password")
		require.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Empty(t, store.Seen)
	})
}

// TestHandleLogin_SignsInWhenLastSeenFails: the stamp is a record for the
// Users page, so a failed write must not cost the driver their sign-in.
func TestHandleLogin_SignsInWhenLastSeenFails(t *testing.T) {
	store := loginTestUser()
	store.SeenErr = errors.New("database is down")

	w := authtest.PostLogin(auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false), "driver@test.com", "password")

	require.Equal(t, http.StatusOK, w.Code)
	resp := authtest.DecodeTokens(t, w)
	assert.NotEmpty(t, resp.AccessToken)
	assert.NotEmpty(t, resp.RefreshToken)
	assert.Equal(t, []int64{1}, store.Seen, "the write was tried")
}

func TestHandleRefresh_RecordsLastSeen(t *testing.T) {
	t.Run("a successful refresh, and not the same token spent again", func(t *testing.T) {
		f, token := refreshStoreWithUser(t)
		handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)
		require.Equal(t, http.StatusOK, authtest.PostRefresh(handler, token).Code)
		assert.Equal(t, []int64{42}, f.Seen)

		require.Equal(t, http.StatusUnauthorized, authtest.PostRefresh(handler, token).Code)
		assert.Equal(t, []int64{42}, f.Seen)
	})

	t.Run("a deactivated user is not recorded", func(t *testing.T) {
		f, token := refreshStoreWithUser(t)
		f.User.Active = false
		require.Equal(t, http.StatusUnauthorized, authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token).Code)
		assert.Empty(t, f.Seen)
	})

	t.Run("an expired token is not recorded", func(t *testing.T) {
		f := authtest.NewFakeRefreshTokens()
		f.User = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: true}
		token := storeRefreshToken(t, f, 42, time.Now().Add(-time.Minute))
		require.Equal(t, http.StatusUnauthorized, authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token).Code)
		assert.Empty(t, f.Seen)
	})

	t.Run("a rate-limited attempt is not recorded", func(t *testing.T) {
		f, token := refreshStoreWithUser(t)
		limiter := auth.NewRefreshRateLimiter()
		defer limiter.Stop()
		handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, limiter, false)
		current := token
		for range auth.RefreshIPLimit {
			w := authtest.PostRefresh(handler, current)
			require.Equal(t, http.StatusOK, w.Code)
			current = authtest.DecodeTokens(t, w).RefreshToken
		}
		require.Len(t, f.Seen, auth.RefreshIPLimit)

		require.Equal(t, http.StatusTooManyRequests, authtest.PostRefresh(handler, current).Code)
		assert.Len(t, f.Seen, auth.RefreshIPLimit)
	})
}

func TestHandleRefresh_RefreshesWhenLastSeenFails(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.SeenErr = errors.New("database is down")

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	require.Equal(t, http.StatusOK, w.Code)
	assert.NotEmpty(t, authtest.DecodeTokens(t, w).RefreshToken)
	assert.Equal(t, []int64{42}, f.Seen, "the write was tried")
}
