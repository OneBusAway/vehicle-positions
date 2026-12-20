package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// storeRefreshToken seeds a token for userID and returns the plaintext the
// client would hold.
func storeRefreshToken(t *testing.T, f *authtest.FakeRefreshTokens, userID int64, expiresAt time.Time) string {
	t.Helper()
	token, err := store.NewOpaqueToken()
	require.NoError(t, err)
	_, err = f.CreateRefreshToken(context.Background(), store.HashOpaqueToken(token), &model.User{ID: userID}, expiresAt)
	require.NoError(t, err)
	return token
}

// refreshStoreWithUser returns a fake holding one active driver plus a valid
// refresh token for them.
func refreshStoreWithUser(t *testing.T) (*authtest.FakeRefreshTokens, string) {
	t.Helper()
	f := authtest.NewFakeRefreshTokens()
	f.User = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: true}
	return f, storeRefreshToken(t, f, 42, time.Now().Add(auth.DefaultRefreshTokenTTL))
}

func TestHandleRefresh_Success(t *testing.T) {
	f, token := refreshStoreWithUser(t)

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	require.Equal(t, http.StatusOK, w.Code)
	resp := authtest.DecodeTokens(t, w)
	require.NotEmpty(t, resp.AccessToken)
	assert.Equal(t, int(auth.DefaultAccessTokenTTL.Seconds()), resp.ExpiresIn)

	claims, err := auth.ParseSessionToken(resp.AccessToken, authtest.TestSecret)
	require.NoError(t, err)
	assert.Equal(t, "42", claims["sub"], "the new access token must belong to the refresh token's user")
	assert.Equal(t, "driver@test.com", claims["email"])
	assert.Equal(t, "driver", claims["role"])
	assert.NotEmpty(t, claims["jti"], "a refreshed token must be revocable too")
}

// TestHandleRefresh_TokenCountsAsIssuedAtTheRotation: the access token counts as
// issued when the refresh was done, under the user lock, not when it was made.
func TestHandleRefresh_TokenCountsAsIssuedAtTheRotation(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.RotatedAt = time.Now().Add(-3 * time.Minute).Truncate(time.Microsecond)

	resp := authtest.DecodeTokens(t, authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token))
	claims, err := auth.ParseSessionToken(resp.AccessToken, authtest.TestSecret)
	require.NoError(t, err)
	issuedAt, ok := auth.TokenIssuedAt(claims)
	require.True(t, ok)
	assert.True(t, f.RotatedAt.Equal(issuedAt), "%s, not %s", f.RotatedAt, issuedAt)
}

// TestHandleRefresh_ReturnsBothTokenAndAccessToken pins the deprecated alias
// on the refresh path as well, so a client can parse both responses with one
// model.
func TestHandleRefresh_ReturnsBothTokenAndAccessToken(t *testing.T) {
	f, token := refreshStoreWithUser(t)

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	require.Equal(t, http.StatusOK, w.Code)
	resp := authtest.DecodeTokens(t, w)
	require.NotEmpty(t, resp.Token)
	assert.Equal(t, resp.AccessToken, resp.Token)
}

func TestHandleRefresh_RotatesToken(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)

	w := authtest.PostRefresh(handler, token)
	require.Equal(t, http.StatusOK, w.Code)
	resp := authtest.DecodeTokens(t, w)

	require.NotEmpty(t, resp.RefreshToken)
	assert.NotEqual(t, token, resp.RefreshToken, "rotation must hand back a different token")

	old, err := f.GetRefreshToken(context.Background(), store.HashOpaqueToken(token))
	require.NoError(t, err)
	require.NotNil(t, old.UsedAt, "the presented token must be marked used")
	assert.WithinDuration(t, time.Now(), *old.UsedAt, time.Minute)

	fresh, err := f.GetRefreshToken(context.Background(), store.HashOpaqueToken(resp.RefreshToken))
	require.NoError(t, err)
	assert.Nil(t, fresh.UsedAt, "the replacement must be unused")
	assert.Equal(t, int64(42), fresh.UserID)
	assert.WithinDuration(t, time.Now().Add(auth.DefaultRefreshTokenTTL), fresh.ExpiresAt, time.Minute)

	// The replacement must itself work, or rotation has broken the chain.
	second := authtest.PostRefresh(handler, resp.RefreshToken)
	assert.Equal(t, http.StatusOK, second.Code)
}

// TestHandleRefresh_RejectsReusedToken replays a token after it has been
// rotated. The replay is refused like any other spent token, and the
// replacement the first refresh handed out stops working too: whoever holds
// it, the thief's copy dies.
func TestHandleRefresh_RejectsReusedToken(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)

	first := authtest.PostRefresh(handler, token)
	require.Equal(t, http.StatusOK, first.Code)
	replacement := authtest.DecodeTokens(t, first).RefreshToken
	require.NotEmpty(t, replacement)

	w := authtest.PostRefresh(handler, token)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, w))
	assert.Equal(t, []int64{42}, f.DeletedUsers, "a replay must revoke the user's refresh tokens")

	after := authtest.PostRefresh(handler, replacement)
	assert.Equal(t, http.StatusUnauthorized, after.Code, "the replacement must not survive a replay of its predecessor")
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, after))
}

// TestHandleRefresh_ReuseRevokeFailureIs500 covers both places a spent token
// is found. If the revocation fails the account is not secured, so the answer
// must not be the 401 that sends the client off to log in again; and the
// retry a 500 invites must attempt the revocation again.
func TestHandleRefresh_ReuseRevokeFailureIs500(t *testing.T) {
	tests := []struct {
		name  string
		spend func(t *testing.T, f *authtest.FakeRefreshTokens, handler http.HandlerFunc, token string)
	}{
		{"already used", func(t *testing.T, _ *authtest.FakeRefreshTokens, handler http.HandlerFunc, token string) {
			require.Equal(t, http.StatusOK, authtest.PostRefresh(handler, token).Code)
		}},
		{"consumed concurrently", func(_ *testing.T, f *authtest.FakeRefreshTokens, _ http.HandlerFunc, _ string) {
			f.RotateLoses = true
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, token := refreshStoreWithUser(t)
			handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)
			tc.spend(t, f, handler, token)
			f.DeleteErr = errors.New("database unavailable")

			w := authtest.PostRefresh(handler, token)
			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.Equal(t, "internal server error", errorBody(t, w))
			assert.Empty(t, f.DeletedUsers)

			f.DeleteErr = nil
			retry := authtest.PostRefresh(handler, token)
			assert.Equal(t, http.StatusUnauthorized, retry.Code)
			assert.Equal(t, []int64{42}, f.DeletedUsers, "retrying with the spent token must revoke")
		})
	}
}

// TestHandleRefresh_SuccessDoesNotRevoke pins that revocation is reserved for
// spent tokens. A normal rotation must leave the user's other sessions alone.
func TestHandleRefresh_SuccessDoesNotRevoke(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	other := storeRefreshToken(t, f, 42, time.Now().Add(auth.DefaultRefreshTokenTTL))
	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)

	require.Equal(t, http.StatusOK, authtest.PostRefresh(handler, token).Code)

	assert.Empty(t, f.DeletedUsers)
	assert.Equal(t, http.StatusOK, authtest.PostRefresh(handler, other).Code, "another session's token must still work")
}

// TestHandleRefresh_UnknownTokenDoesNotRevoke: an unknown token names no user,
// so there is nobody to revoke.
func TestHandleRefresh_UnknownTokenDoesNotRevoke(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	unknown, err := store.NewOpaqueToken()
	require.NoError(t, err)
	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)

	w := authtest.PostRefresh(handler, unknown)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	assert.Empty(t, f.DeletedUsers)
	assert.Equal(t, http.StatusOK, authtest.PostRefresh(handler, token).Code, "the user's real token must still work")
}

func TestHandleRefresh_RejectsExpiredToken(t *testing.T) {
	f := authtest.NewFakeRefreshTokens()
	f.User = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: true}
	token := storeRefreshToken(t, f, 42, time.Now().Add(-time.Second))

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, w))
	assert.Empty(t, f.DeletedUsers, "an expired token that was never used is not a replay")
}

func TestHandleRefresh_RejectsUnknownToken(t *testing.T) {
	f, _ := refreshStoreWithUser(t)

	unknown, err := store.NewOpaqueToken()
	require.NoError(t, err)

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), unknown)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, w))
}

// TestHandleRefresh_RejectionsAreIndistinguishable is the guard on the
// property the individual rejection tests only assert one at a time: an
// attacker holding a token must not be able to tell an unknown token from an
// expired or spent one.
func TestHandleRefresh_RejectionsAreIndistinguishable(t *testing.T) {
	handler := func(f *authtest.FakeRefreshTokens) http.HandlerFunc {
		return auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)
	}

	spentStore, spent := refreshStoreWithUser(t)
	require.Equal(t, http.StatusOK, authtest.PostRefresh(handler(spentStore), spent).Code)

	expiredStore := authtest.NewFakeRefreshTokens()
	expiredStore.User = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: true}
	expired := storeRefreshToken(t, expiredStore, 42, time.Now().Add(-time.Second))

	unknownStore, _ := refreshStoreWithUser(t)
	unknown, err := store.NewOpaqueToken()
	require.NoError(t, err)

	deactivatedStore := authtest.NewFakeRefreshTokens()
	deactivatedStore.User = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: false}
	deactivated := storeRefreshToken(t, deactivatedStore, 42, time.Now().Add(auth.DefaultRefreshTokenTTL))

	tests := []struct {
		name  string
		store *authtest.FakeRefreshTokens
		token string
	}{
		{"already used", spentStore, spent},
		{"expired", expiredStore, expired},
		{"unknown", unknownStore, unknown},
		{"deactivated user", deactivatedStore, deactivated},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := authtest.PostRefresh(handler(tc.store), tc.token)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, w),
				"every rejection must return an identical body")
		})
	}
}

func TestHandleRefresh_RejectsDeactivatedUser(t *testing.T) {
	f := authtest.NewFakeRefreshTokens()
	f.User = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: false}
	token := storeRefreshToken(t, f, 42, time.Now().Add(auth.DefaultRefreshTokenTTL))

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, w))

	stored, err := f.GetRefreshToken(context.Background(), store.HashOpaqueToken(token))
	require.NoError(t, err)
	assert.Nil(t, stored.UsedAt, "a rejected refresh must not consume the token")
}

// TestHandleRefresh_UserLookupError covers review item 5 on #62: a database
// failure looking up the token's owner is a 500, not a 401, and must not
// consume the token.
func TestHandleRefresh_UserLookupError(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.UserErr = errors.New("database unavailable")

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))

	f.UserErr = nil
	stored, err := f.GetRefreshToken(context.Background(), store.HashOpaqueToken(token))
	require.NoError(t, err)
	assert.Nil(t, stored.UsedAt, "a transient failure must leave the token usable")
}

func TestHandleRefresh_TokenLookupError(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.GetErr = errors.New("database unavailable")

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
}

func TestHandleRefresh_RotationError(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.RotateErr = errors.New("database unavailable")

	w := authtest.PostRefresh(auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false), token)

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
}

// TestHandleRefresh_ConcurrentLossRevokes covers the compare-and-set path: the
// row was consumed between the read and the update, so no token is issued and
// the user's tokens are revoked. winner stands in for the replacement the
// concurrent request was handed. If that request was a thief's, nobody will
// ever replay winner, so this is the only chance to revoke it.
func TestHandleRefresh_ConcurrentLossRevokes(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	winner := storeRefreshToken(t, f, 42, time.Now().Add(auth.DefaultRefreshTokenTTL))
	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)
	f.RotateLoses = true

	w := authtest.PostRefresh(handler, token)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, w))
	assert.Equal(t, []int64{42}, f.DeletedUsers, "losing the rotation race must revoke the user's refresh tokens")

	f.RotateLoses = false
	assert.Equal(t, http.StatusUnauthorized, authtest.PostRefresh(handler, winner).Code,
		"the race winner's token must not survive")
}

func TestHandleRefresh_RateLimited(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	limiter := auth.NewRefreshRateLimiter()
	defer limiter.Stop()

	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, limiter, false)

	// Each refresh rotates, so present the token the previous call returned
	// and stay on the success path until the limiter itself trips.
	current := token
	for range auth.RefreshIPLimit {
		w := authtest.PostRefresh(handler, current)
		require.Equal(t, http.StatusOK, w.Code)
		current = authtest.DecodeTokens(t, w).RefreshToken
	}

	w := authtest.PostRefresh(handler, current)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "too many attempts", errorBody(t, w))
	assert.Equal(t, "60", w.Header().Get("Retry-After"))
}

// TestHandleRefresh_RateLimitedBeforeStore verifies the limiter runs before
// the store is touched, so a flood cannot be turned into database load.
func TestHandleRefresh_RateLimitedBeforeStore(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.GetErr = errors.New("the store must not be reached")
	limiter := auth.NewRefreshRateLimiter()
	defer limiter.Stop()

	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, limiter, false)
	for range auth.RefreshIPLimit {
		require.Equal(t, http.StatusInternalServerError, authtest.PostRefresh(handler, token).Code)
	}

	w := authtest.PostRefresh(handler, token)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestHandleRefresh_MalformedBody(t *testing.T) {
	f, _ := refreshStoreWithUser(t)
	handler := auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)

	tests := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantError   string
	}{
		{"empty body", "application/json", "", http.StatusBadRequest, "invalid JSON"},
		{"malformed JSON", "application/json", "{bad", http.StatusBadRequest, "invalid JSON"},
		{"unknown field", "application/json", `{"refresh_token":"x","extra":1}`, http.StatusBadRequest, "unknown field"},
		{"trailing data", "application/json", `{"refresh_token":"x"}{"more":1}`, http.StatusBadRequest, "trailing data"},
		{"missing token", "application/json", `{}`, http.StatusBadRequest, "refresh_token is required"},
		{"empty token", "application/json", `{"refresh_token":""}`, http.StatusBadRequest, "refresh_token is required"},
		{"wrong content type", "text/plain", `{"refresh_token":"x"}`, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"charset parameter accepted", "application/json; charset=utf-8", `{"refresh_token":"nosuchtoken"}`, http.StatusUnauthorized, auth.InvalidRefreshTokenMessage},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewReader([]byte(tc.body)))
			req.Header.Set("Content-Type", tc.contentType)
			w := httptest.NewRecorder()
			handler(w, req)

			assert.Equal(t, tc.wantStatus, w.Code)
			assert.Contains(t, errorBody(t, w), tc.wantError)
		})
	}
}

// TestHandleRefresh_OversizedBody pins the MaxBytesReader cap on this
// unauthenticated endpoint.
func TestHandleRefresh_OversizedBody(t *testing.T) {
	f, _ := refreshStoreWithUser(t)

	huge := `{"refresh_token":"` + string(bytes.Repeat([]byte("a"), 2<<10)) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewReader([]byte(huge)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)(w, req)

	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.Equal(t, "request body too large", errorBody(t, w))
}

// TestAccessTokenTTL_Boundary pins the configured access lifetime end to end:
// a token is accepted just inside its TTL and rejected just outside it.
func TestAccessTokenTTL_Boundary(t *testing.T) {
	user := &model.User{ID: 1, Email: "driver@test.com", Role: "driver", Active: true}

	tests := []struct {
		name       string
		ttl        time.Duration
		wantStatus int
	}{
		{"just inside the TTL", time.Minute, http.StatusOK},
		{"just outside the TTL", -time.Second, http.StatusUnauthorized},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			token, err := authtest.GenerateJWT(user, authtest.TestSecret, tc.ttl)
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

			assert.Equal(t, tc.wantStatus, w.Code)
		})
	}
}

// TestGenerateJWT_UsesGivenTTL pins that the lifetime comes from the argument
// rather than a constant inside authtest.GenerateJWT. The two defaults happen
// to agree today — the access TTL stays at 24h until the Android client can
// refresh — so the test uses TTLs that differ, which is the property that has
// to hold when ACCESS_TOKEN_TTL is lowered.
func TestGenerateJWT_UsesGivenTTL(t *testing.T) {
	user := &model.User{ID: 1, Email: "driver@test.com", Role: "driver"}

	short, err := authtest.GenerateJWT(user, authtest.TestSecret, 15*time.Minute)
	require.NoError(t, err)
	long, err := authtest.GenerateJWT(user, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)

	shortExp := expiryOf(t, short)
	longExp := expiryOf(t, long)

	assert.WithinDuration(t, time.Now().Add(15*time.Minute), shortExp, time.Minute)
	assert.WithinDuration(t, time.Now().Add(auth.SessionLifetime), longExp, time.Minute)
	assert.True(t, longExp.After(shortExp), "a longer TTL must produce a later expiry")
}

// expiryOf returns a signed token's exp claim.
func expiryOf(t *testing.T, tokenStr string) time.Time {
	t.Helper()
	claims, err := auth.ParseSessionToken(tokenStr, authtest.TestSecret)
	require.NoError(t, err)
	exp, err := claims.GetExpirationTime()
	require.NoError(t, err)
	require.NotNil(t, exp)
	return exp.Time
}

// TestLoginRefreshLogoutFlow walks the whole credential lifecycle through the
// real handlers: log in, renew, log out, and find the renewed refresh token
// refused. The last step is the one that matters — a logout the client can
// undo by refreshing is not a logout.
func TestLoginRefreshLogoutFlow(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), store.BcryptCost)
	require.NoError(t, err)
	users := &authtest.MockUserStore{User: &model.User{
		ID:           11,
		Email:        "driver@test.com",
		PasswordHash: string(hash),
		Role:         "driver",
		Active:       true,
	}}
	refreshTokens := authtest.NewFakeRefreshTokens()
	refreshTokens.User = &store.UserResponse{ID: 11, Email: "driver@test.com", Role: "driver", Active: true}
	revocations := authtest.NewFakeRevocations()

	login := auth.HandleLogin(users, refreshTokens, noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(login, "driver@test.com", "password")
	require.Equal(t, http.StatusOK, w.Code)
	issued := authtest.DecodeTokens(t, w)
	require.NotEmpty(t, issued.RefreshToken)

	refresh := auth.HandleRefreshToken(refreshTokens, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w = authtest.PostRefresh(refresh, issued.RefreshToken)
	require.Equal(t, http.StatusOK, w.Code)
	renewed := authtest.DecodeTokens(t, w)
	require.NotEmpty(t, renewed.RefreshToken)

	authed := auth.RequireAuth(authtest.TestSecret, revocations)
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+renewed.AccessToken)
	logoutRec := httptest.NewRecorder()
	authed(auth.HandleLogout(revocations, refreshTokens, false)).ServeHTTP(logoutRec, logoutReq)
	require.Equal(t, http.StatusNoContent, logoutRec.Code)

	after := authtest.PostRefresh(refresh, renewed.RefreshToken)
	assert.Equal(t, http.StatusUnauthorized, after.Code,
		"logging out must invalidate the refresh token, not just the access token")
	assert.Equal(t, auth.InvalidRefreshTokenMessage, errorBody(t, after))
}

func TestHandleRefresh_TypeMismatchSanitized(t *testing.T) {
	f, _ := refreshStoreWithUser(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", bytes.NewReader([]byte(`{"refresh_token":7}`)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	auth.HandleRefreshToken(f, authtest.TestSecret, authtest.TestTTLs, nil, false)(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	assert.Contains(t, resp["error"], `invalid JSON: field "refresh_token" has invalid type`)
	assert.NotContains(t, resp["error"], "Go struct field")
}
