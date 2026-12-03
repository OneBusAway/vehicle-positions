package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// mockUserStore implements UserFetcher for tests. seen records each
// last_seen_at stamp; seenErr makes the stamp fail.
type mockUserStore struct {
	user    *model.User
	err     error
	seen    []int64
	seenErr error
}

var testSecret = []byte("super-secret-test-key-32-bytes!!")

// noFailedSignIns notes no failed sign-in, for the tests that are not about
// the audit log's record of them.
type noFailedSignIns struct{}

func (noFailedSignIns) NoteFailedSignIn(*model.User, string, string) {}

func (m *mockUserStore) GetUserByEmail(ctx context.Context, email string) (*model.User, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.user, nil
}

func (m *mockUserStore) UpdateUserLastSeen(_ context.Context, id int64) error {
	m.seen = append(m.seen, id)
	return m.seenErr
}

// generateJWT is the token of a sign-in done now.
func generateJWT(user *model.User, secret []byte, ttl time.Duration) (string, error) {
	return generateJWTIssuedAt(user, secret, ttl, time.Now())
}

func postLogin(handler http.HandlerFunc, email, password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(LoginRequest{Email: email, Password: password})
	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestHandleLogin_Success(t *testing.T) {
	store := &mockUserStore{user: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}

	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(handler, "driver@test.com", "password")

	assert.Equal(t, http.StatusOK, w.Code)

	var resp LoginResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.NotEmpty(t, resp.Token)
}

// loginTestUser is an active driver whose password is "password".
func loginTestUser() *mockUserStore {
	return &mockUserStore{user: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}
}

// TestHandleLogin_ReturnsBothTokenAndAccessToken guards the decision in this
// PR that departs from #62: the response gained access_token but kept token.
// If these two ever stop agreeing, clients reading either field are broken.
func TestHandleLogin_ReturnsBothTokenAndAccessToken(t *testing.T) {
	handler := handleLogin(loginTestUser(), newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(handler, "driver@test.com", "password")

	require.Equal(t, http.StatusOK, w.Code)
	resp := decodeTokens(t, w)

	require.NotEmpty(t, resp.AccessToken)
	require.NotEmpty(t, resp.Token)
	assert.Equal(t, resp.AccessToken, resp.Token, "the deprecated alias must carry the access token verbatim")
	assert.Equal(t, int(defaultAccessTokenTTL.Seconds()), resp.ExpiresIn)
}

// TestLoginResponse_BackwardCompatibleJSON guards clients this repo cannot
// test: tools an agency wrote itself, and older app releases, that still read
// the deprecated `token` field the README promises to keep. The apps and the
// simulator in this repo read access_token, so none of their tests would
// notice the field going. It asserts on raw JSON rather than the struct,
// because the struct is exactly what a refactor dropping the field would
// change.
func TestLoginResponse_BackwardCompatibleJSON(t *testing.T) {
	handler := handleLogin(loginTestUser(), newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(handler, "driver@test.com", "password")
	require.Equal(t, http.StatusOK, w.Code)

	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))

	for _, field := range []string{"token", "access_token", "refresh_token", "expires_in"} {
		assert.Contains(t, raw, field, "the login response must keep the %q field", field)
	}

	var token string
	require.NoError(t, json.Unmarshal(raw["token"], &token))
	assert.NotEmpty(t, token, `"token" must stay non-empty: an existing client that reads it would otherwise get ""`)
}

func TestHandleLogin_ReturnsRefreshToken(t *testing.T) {
	refreshTokens := newFakeRefreshTokens()
	handler := handleLogin(loginTestUser(), refreshTokens, noFailedSignIns{}, testSecret, testTTLs, nil, false)

	w := postLogin(handler, "driver@test.com", "password")
	require.Equal(t, http.StatusOK, w.Code)
	resp := decodeTokens(t, w)

	require.NotEmpty(t, resp.RefreshToken)
	assert.Equal(t, 1, refreshTokens.createCalls, "login must store exactly one refresh token")

	stored, err := refreshTokens.GetRefreshToken(context.Background(), store.HashRefreshToken(resp.RefreshToken))
	require.NoError(t, err, "the stored row must be findable by the hash of the returned token")
	assert.Equal(t, int64(1), stored.UserID)
	assert.Nil(t, stored.UsedAt)
	assert.WithinDuration(t, time.Now().Add(defaultRefreshTokenTTL), stored.ExpiresAt, time.Minute)

	_, err = refreshTokens.GetRefreshToken(context.Background(), resp.RefreshToken)
	assert.ErrorIs(t, err, store.ErrRefreshTokenNotFound, "the token itself must never be stored, only its hash")
}

// TestHandleLogin_RefreshTokenStoreError covers review item 4 on #62: the
// path where the refresh token cannot be persisted was untested. Handing back
// an access token with no way to renew it is worse than a failed login the
// client can retry.
func TestHandleLogin_RefreshTokenStoreError(t *testing.T) {
	refreshTokens := newFakeRefreshTokens()
	refreshTokens.createErr = errors.New("database unavailable")
	handler := handleLogin(loginTestUser(), refreshTokens, noFailedSignIns{}, testSecret, testTTLs, nil, false)

	w := postLogin(handler, "driver@test.com", "password")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
}

func TestHandleLogin_WrongPassword(t *testing.T) {
	store := &mockUserStore{user: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}

	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(handler, "driver@test.com", "wrongpassword")

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "invalid email or password", resp["error"])
}

func TestHandleLogin_DeactivatedUser(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	require.NoError(t, err)
	store := &mockUserStore{user: &model.User{
		ID:           7,
		Email:        "gone@test.com",
		PasswordHash: string(hash),
		Role:         "driver",
		Active:       false,
	}}

	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(handler, "gone@test.com", "password123")

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	err = json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "invalid email or password", resp["error"])
}

func TestHandleLogin_UserNotFound(t *testing.T) {
	store := &mockUserStore{err: store.ErrUserNotFound}

	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(handler, "nobody@test.com", "password")

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestHandleLogin_MissingFields(t *testing.T) {
	store := &mockUserStore{}
	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)

	tests := []struct {
		name     string
		email    string
		password string
	}{
		{"missing email", "", "password"},
		{"missing password", "driver@test.com", ""},
		{"missing both", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := postLogin(handler, tc.email, tc.password)
			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestHandleLogin_RateLimited verifies the limiter is checked before the
// store is touched: once the per-email window is exhausted, further attempts
// get 429 even against a store that would otherwise succeed.
func TestHandleLogin_RateLimited(t *testing.T) {
	store := &mockUserStore{user: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}
	limiter := NewLoginRateLimiter()
	defer limiter.Stop()

	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, limiter, false)

	for range loginEmailLimit {
		w := postLogin(handler, "driver@test.com", "wrongpassword")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	}

	w := postLogin(handler, "driver@test.com", "password")
	assert.Equal(t, http.StatusTooManyRequests, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "too many attempts", resp["error"])
}

func TestHandleLogin_InvalidJSON(t *testing.T) {
	store := &mockUserStore{}
	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)

	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader([]byte("{bad json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func dummyHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func TestRequireAuth_MissingHeader(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	w := httptest.NewRecorder()

	requireAuth(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireAuth_MalformedHeader(t *testing.T) {
	tests := []struct {
		name   string
		header string
	}{
		{"no bearer prefix", "sometoken"},
		{"wrong scheme", "Basic sometoken"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/locations", nil)
			req.Header.Set("Authorization", tc.header)
			w := httptest.NewRecorder()

			requireAuth(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)

			assert.Equal(t, http.StatusUnauthorized, w.Code)
		})
	}
}

func TestRequireAuth_InvalidToken(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer notavalidtoken")
	w := httptest.NewRecorder()

	requireAuth(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireAuth_ExpiredToken(t *testing.T) {
	claims := jwt.MapClaims{
		"sub": 1,
		"exp": time.Now().Add(-1 * time.Hour).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenStr, _ := token.SignedString(testSecret)

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	rr := httptest.NewRecorder()

	middleware := requireAuth(testSecret, newFakeRevocations())
	handler := middleware(dummyHandler())

	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestRequireAuth_ValidToken(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := r.Context().Value(claimsKey).(jwt.MapClaims)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		assert.Equal(t, "driver@test.com", claims["email"])
		w.WriteHeader(http.StatusOK)
	})

	requireAuth(testSecret, newFakeRevocations())(handler).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireAuthCookieFallback(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 3, Email: "admin@test.com", Role: "admin", Active: true}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := requireAuth(testSecret, newFakeRevocations())(next)

	t.Run("cookie only → 200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	})
	t.Run("invalid bearer + valid cookie → 401, no fallback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer garbage")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
	t.Run("malformed header + valid cookie → 401, no fallback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Basic abc")
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
	t.Run("bad cookie only → 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "garbage"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
}

func TestGenerateJWT_Claims(t *testing.T) {
	user := &model.User{ID: 42, Email: "driver@transit.com", Role: "driver"}

	tokenStr, err := generateJWT(user, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
		return testSecret, nil
	})
	require.NoError(t, err)

	claims, ok := token.Claims.(jwt.MapClaims)
	require.True(t, ok)

	assert.Equal(t, "42", claims["sub"])
	assert.Equal(t, "driver@transit.com", claims["email"])
	assert.Equal(t, "driver", claims["role"])
	assert.Equal(t, "vehicle-positions-api", claims["iss"])

	exp, ok := claims["exp"].(float64)
	require.True(t, ok)
	assert.True(t, exp > float64(time.Now().Unix()))
}

func TestRequireAuth_WrongSecret(t *testing.T) {
	wrongSecret := []byte("the-wrong-secret-key-32-bytes-!!")

	user := &model.User{ID: 1, Email: "hacker@evil.com", Role: "admin"}
	tokenStr, _ := generateJWT(user, wrongSecret, defaultAccessTokenTTL)

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	rr := httptest.NewRecorder()

	middleware := requireAuth(testSecret, newFakeRevocations())
	handler := middleware(dummyHandler())

	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestRequireAuth_AlgorithmConfusion(t *testing.T) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":1}`))

	tokenStr := header + "." + payload + "."

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	rr := httptest.NewRecorder()

	middleware := requireAuth(testSecret, newFakeRevocations())
	handler := middleware(dummyHandler())

	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestRequireAdmin_AdminAllowed(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 1, Email: "admin@test.com", Role: "admin"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	var receivedRole string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := r.Context().Value(claimsKey).(jwt.MapClaims)
		require.True(t, ok)
		receivedRole, _ = claims["role"].(string)
		w.WriteHeader(http.StatusOK)
	})

	requireAuth(testSecret, newFakeRevocations())(requireAdmin(false)(handler)).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "admin", receivedRole)
}

func TestRequireAdmin_DriverDenied(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 2, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	requireAuth(testSecret, newFakeRevocations())(requireAdmin(false)(dummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)

	var resp map[string]string
	err = json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "admin access required", resp["error"])
}

func TestRequireAdmin_MissingClaims(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()

	requireAdmin(false)(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "unauthorized", resp["error"])
}

func TestRequireAdmin_EmptyRole(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 3, Email: "empty@test.com", Role: ""}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	// Over the real chain requireAuth now rejects any role outside the
	// staff roles at the door, so the token never reaches requireAdmin.
	requireAuth(testSecret, newFakeRevocations())(requireAdmin(false)(dummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "forbidden", errorBody(t, w))

	// requireAdmin itself still denies an empty role when reached directly.
	w = httptest.NewRecorder()
	req = req.WithContext(contextWithClaims(req.Context(), jwt.MapClaims{"sub": "3", "role": ""}))
	requireAdmin(false)(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "admin access required", errorBody(t, w))
}

func TestRequireAdmin_InvalidRoleType(t *testing.T) {
	// Manually craft JWT with role as a number instead of string
	now := time.Now()
	claims := jwt.MapClaims{
		"sub":   "99",
		"email": "bad@test.com",
		"role":  123,
		"exp":   now.Add(24 * time.Hour).Unix(),
		"iat":   now.Unix(),
		"iss":   "vehicle-positions-api",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenStr, err := token.SignedString(testSecret)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	w := httptest.NewRecorder()

	// A non-string role reads as "" to requireAuth's role check, so the
	// request is denied at the door before requireAdmin runs.
	requireAuth(testSecret, newFakeRevocations())(requireAdmin(false)(dummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "forbidden", errorBody(t, w))

	// requireAdmin itself still denies a non-string role when reached directly.
	w = httptest.NewRecorder()
	req = req.WithContext(contextWithClaims(req.Context(), claims))
	requireAdmin(false)(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "admin access required", errorBody(t, w))
}

func TestRequireAdmin_NoAuthHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()

	requireAuth(testSecret, newFakeRevocations())(requireAdmin(false)(dummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireAuth_RejectsRiderRole(t *testing.T) {
	riderTok, _ := generateRiderJWT("rider-1", testSecret, time.Hour)
	called := false
	h := requireAuth(testSecret, newFakeRevocations())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer "+riderTok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, called)
	assert.Equal(t, "forbidden", errorBody(t, w))
}

// fakeRevocations is an in-memory TokenChecker/TokenRevoker for middleware and
// handler tests. Setting err makes both methods fail, which exercises the
// fail-closed paths.
type fakeRevocations struct {
	revoked       map[string]struct{}
	err           error
	lastUserID    int64
	lastExpiresAt time.Time
	revokeCalls   int
	inactive      map[int64]bool
	userErr       error // fails only IsUserActiveInRole
	revokeErr     error // fails only RevokeToken
	// signOuts are the accounts RevokeToken was told to record signing out,
	// as the store would for a jti not revoked before.
	signOuts []audit.AuditActor
}

func newFakeRevocations() *fakeRevocations {
	return &fakeRevocations{revoked: make(map[string]struct{})}
}

func (f *fakeRevocations) IsTokenRevoked(_ context.Context, jti string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	_, ok := f.revoked[jti]
	return ok, nil
}

// IsUserActiveInRole treats every user as active unless listed in inactive,
// and as still holding whatever role their token claims.
func (f *fakeRevocations) IsUserActiveInRole(_ context.Context, userID int64, _ string, _ time.Time) (bool, error) {
	if f.userErr != nil {
		return false, f.userErr
	}
	if f.err != nil {
		return false, f.err
	}
	return !f.inactive[userID], nil
}

func (f *fakeRevocations) RevokeToken(ctx context.Context, jti string, userID int64, expiresAt time.Time) error {
	if f.err != nil {
		return f.err
	}
	if f.revokeErr != nil {
		return f.revokeErr
	}
	if actor, ok := audit.SessionActor(ctx); ok {
		f.signOuts = append(f.signOuts, actor)
	}
	f.revokeCalls++
	f.lastUserID = userID
	f.lastExpiresAt = expiresAt
	f.revoked[jti] = struct{}{}
	return nil
}

var _ store.TokenChecker = (*fakeRevocations)(nil)
var _ store.TokenRevoker = (*fakeRevocations)(nil)

// jtiOf extracts the jti claim from a signed token.
func jtiOf(t *testing.T, tokenStr string) string {
	t.Helper()
	claims, err := parseSessionToken(tokenStr, testSecret)
	require.NoError(t, err)
	jti, ok := claims["jti"].(string)
	require.True(t, ok, "token must carry a string jti")
	require.NotEmpty(t, jti)
	return jti
}

// errorBody decodes a JSON error response and returns its "error" field.
func errorBody(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp["error"]
}

func TestGenerateJWT_IncludesJti(t *testing.T) {
	tokenStr, err := generateJWT(&model.User{ID: 7, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	claims, err := parseSessionToken(tokenStr, testSecret)
	require.NoError(t, err)

	jti, ok := claims["jti"].(string)
	require.True(t, ok, "jti must be present and a string")
	assert.NotEmpty(t, jti)
	assert.Len(t, jti, 32, "128 random bits, hex-encoded")
}

func TestGenerateJWT_JtiIsUnique(t *testing.T) {
	user := &model.User{ID: 7, Email: "driver@test.com", Role: "driver"}

	first, err := generateJWT(user, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	second, err := generateJWT(user, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	assert.NotEqual(t, jtiOf(t, first), jtiOf(t, second),
		"each token needs its own identifier, or revoking one revokes them all")
}

func TestNewJTI_Unique(t *testing.T) {
	seen := make(map[string]struct{}, 100)
	for i := 0; i < 100; i++ {
		jti, err := newJTI()
		require.NoError(t, err)
		require.NotEmpty(t, jti)
		_, dup := seen[jti]
		require.False(t, dup, "newJTI must not repeat")
		seen[jti] = struct{}{}
	}
	assert.Len(t, seen, 100)
}

func TestRequireAuth_RejectsRevokedToken(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := newFakeRevocations()
	revocations.revoked[jtiOf(t, token)] = struct{}{}

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	requireAuth(testSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w),
		"a revoked token must be indistinguishable from a malformed one")
	assert.False(t, reached, "the downstream handler must not run")
}

func TestRequireAuth_AllowsUnrevokedToken(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	// A different token is revoked: the check must be per-jti, not per-user.
	other, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	revocations := newFakeRevocations()
	revocations.revoked[jtiOf(t, other)] = struct{}{}

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		claims, ok := r.Context().Value(claimsKey).(jwt.MapClaims)
		require.True(t, ok, "claims must reach the downstream handler")
		assert.Equal(t, jtiOf(t, token), claims["jti"])
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	requireAuth(testSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.True(t, reached, "the downstream handler must run")
}

// signedWithoutJti signs a token shaped like generateJWT's output minus the
// jti claim, as tokens issued before revocation existed were.
func signedWithoutJti(t *testing.T, role string) string {
	t.Helper()
	claims := jwt.MapClaims{
		"sub":   "1",
		"email": role + "@test.com",
		"role":  role,
		"exp":   time.Now().Add(time.Hour).Unix(),
		"iat":   time.Now().Unix(),
		"iss":   "vehicle-positions-api",
	}
	tokenStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(testSecret)
	require.NoError(t, err)
	return tokenStr
}

// TestRequireAuth_RejectsStaffTokenWithoutJti: a staff token with no jti
// could never be revoked, so it is refused on both token paths.
// Not safe for t.Parallel(); uses global logger.
func TestRequireAuth_RejectsStaffTokenWithoutJti(t *testing.T) {
	for _, role := range []string{model.RoleDriver, model.RoleAdmin} {
		t.Run(role+" header", func(t *testing.T) {
			var logs bytes.Buffer
			original := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
			t.Cleanup(func() { slog.SetDefault(original) })

			req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
			req.Header.Set("Authorization", "Bearer "+signedWithoutJti(t, role))
			w := httptest.NewRecorder()
			requireAuth(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)

			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Equal(t, "invalid token", decodeError(t, w))
			assert.Contains(t, logs.String(), "rejected staff token without jti")
		})
	}

	t.Run("admin cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: signedWithoutJti(t, model.RoleAdmin)})
		_, ok := adminClaimsFromCookie(req, testSecret, newFakeRevocations())
		assert.False(t, ok, "the admin UI must refuse the same token")
	})
}

// TestRequireRider_AcceptsTokenWithoutJti: rider tokens carry no jti by
// design, so the staff rule above must not lock riders out.
func TestRequireRider_AcceptsTokenWithoutJti(t *testing.T) {
	tok, err := generateRiderJWT("rider-1", testSecret, time.Hour)
	require.NoError(t, err)
	claims, err := parseSessionToken(tok, testSecret)
	require.NoError(t, err)
	require.NotContains(t, claims, "jti", "the exemption only matters while rider tokens have no jti")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/rider/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	requireRider(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireAuth_CheckerErrorFailsClosed(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := newFakeRevocations()
	revocations.err = errors.New("database unavailable")

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	requireAuth(testSecret, revocations)(next).ServeHTTP(w, req)

	assert.NotEqual(t, http.StatusOK, w.Code, "an undecidable revocation check must not allow the request")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
	assert.False(t, reached, "the downstream handler must not run")
}

// TestRequireAuth_RejectsTokenWithoutExp pins the tightened parseSessionToken:
// a signed token with no exp is not one generateJWT issued, and a revocation
// row could not record an expiry for it.
func TestRequireAuth_RejectsTokenWithoutExp(t *testing.T) {
	claims := jwt.MapClaims{
		"sub":   "1",
		"email": "driver@test.com",
		"role":  "driver",
		"jti":   "abc123",
		"iat":   time.Now().Unix(),
		"iss":   "vehicle-positions-api",
	}
	tokenStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(testSecret)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	w := httptest.NewRecorder()
	requireAuth(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
}

// TestRequireAuthCookiePath_RejectsRevokedToken is the divergence guard for
// requireAuth's cookie fallback: the admin UI's vp_session cookie carries the
// same JWT as the Authorization header, so revocation must be enforced no
// matter which one delivers it.
func TestRequireAuthCookiePath_RejectsRevokedToken(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 3, Email: "admin@test.com", Role: "admin", Active: true}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := newFakeRevocations()
	revocations.revoked[jtiOf(t, token)] = struct{}{}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	w := httptest.NewRecorder()
	requireAuth(testSecret, revocations)(dummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
}

// logoutRequest builds an authenticated logout request whose context carries
// the claims requireAuth would have put there.
func logoutRequest(t *testing.T, tokenStr string) *http.Request {
	t.Helper()
	claims, err := parseSessionToken(tokenStr, testSecret)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	return req.WithContext(contextWithClaims(req.Context(), claims))
}

func TestHandleLogout_Returns204(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	handleLogout(newFakeRevocations(), newFakeRefreshTokens(), false)(w, logoutRequest(t, token))

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String(), "204 means no body")
}

func TestHandleLogout_RevokesCallerToken(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := newFakeRevocations()
	w := httptest.NewRecorder()
	handleLogout(revocations, newFakeRefreshTokens(), false)(w, logoutRequest(t, token))

	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Contains(t, revocations.revoked, jtiOf(t, token), "the caller's own jti must be revoked")
	assert.Equal(t, int64(5), revocations.lastUserID, "user_id comes from the string sub claim")
	assert.WithinDuration(t, time.Now().Add(defaultAccessTokenTTL), revocations.lastExpiresAt, time.Minute,
		"expires_at must be the token's own exp")
}

// TestHandleLogout_Idempotent covers the handler and store contract: a repeat
// logout must not error. End to end the second call actually gets a 401,
// because requireAuth rejects the now-revoked token before the handler runs —
// the idempotency that matters is the store's ON CONFLICT DO NOTHING.
func TestHandleLogout_Idempotent(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := newFakeRevocations()
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		handleLogout(revocations, newFakeRefreshTokens(), false)(w, logoutRequest(t, token))
		assert.Equal(t, http.StatusNoContent, w.Code, "a repeat logout must not error")
	}
	assert.Equal(t, 2, revocations.revokeCalls, "both calls reach the store; the store deduplicates")
}

// TestHandleLogout_DeletesRefreshTokens pins the half of logout that
// revocation alone does not cover: a revoked access token is worthless if the
// caller can trade a surviving refresh token for a new one.
func TestHandleLogout_DeletesRefreshTokens(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	refreshTokens := newFakeRefreshTokens()
	kept := storeRefreshToken(t, refreshTokens, 6, time.Now().Add(defaultRefreshTokenTTL))
	revoked := storeRefreshToken(t, refreshTokens, 5, time.Now().Add(defaultRefreshTokenTTL))

	w := httptest.NewRecorder()
	handleLogout(newFakeRevocations(), refreshTokens, false)(w, logoutRequest(t, token))

	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []int64{5}, refreshTokens.deletedUsers, "only the caller's tokens may be deleted")

	_, err = refreshTokens.GetRefreshToken(context.Background(), store.HashRefreshToken(revoked))
	assert.ErrorIs(t, err, store.ErrRefreshTokenNotFound, "the caller's refresh token must be gone")

	_, err = refreshTokens.GetRefreshToken(context.Background(), store.HashRefreshToken(kept))
	assert.NoError(t, err, "another user's refresh token must survive")
}

// Not safe for t.Parallel(); uses global logger.
func TestHandleLogout_RefreshTokenDeleteError(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	refreshTokens := newFakeRefreshTokens()
	refreshTokens.deleteErr = errors.New("database unavailable")
	revocations := newFakeRevocations()

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := httptest.NewRecorder()
	handleLogout(revocations, refreshTokens, false)(w, logoutRequest(t, token))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
	assert.Contains(t, logs.String(), "failed to delete refresh tokens")
	assert.Zero(t, revocations.revokeCalls,
		"a logout that could not clear refresh tokens must report failure rather than half-finish")
}

func TestHandleLogout_MissingClaims(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	w := httptest.NewRecorder()
	handleLogout(newFakeRevocations(), newFakeRefreshTokens(), false)(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "unauthorized", errorBody(t, w))
}

// Not safe for t.Parallel(); uses global logger.
func TestHandleLogout_StoreError(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := newFakeRevocations()
	revocations.err = errors.New("database unavailable")

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := httptest.NewRecorder()
	handleLogout(revocations, newFakeRefreshTokens(), false)(w, logoutRequest(t, token))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
	assert.Contains(t, logs.String(), "failed to revoke token",
		"a failed revocation must be logged, not swallowed")
}

// TestLoginLogoutRevokeFlow walks the whole lifecycle through the real mux:
// log in, use the token, log out, then find the same token rejected.
func TestLoginLogoutRevokeFlow(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), store.BcryptCost)
	require.NoError(t, err)
	users := &mockUserStore{user: &model.User{
		ID:           11,
		Email:        "driver@test.com",
		PasswordHash: string(hash),
		Role:         "driver",
		Active:       true,
	}}
	revocations := newFakeRevocations()

	login := handleLogin(users, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false)
	w := postLogin(login, "driver@test.com", "password")
	require.Equal(t, http.StatusOK, w.Code)
	var loginResp LoginResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&loginResp))
	require.NotEmpty(t, loginResp.Token)

	authed := requireAuth(testSecret, revocations)
	protected := authed(dummyHandler())

	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()
		protected.ServeHTTP(rec, req)
		return rec
	}

	require.Equal(t, http.StatusOK, call().Code, "the fresh token must work")

	logoutReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	logoutReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	logoutRec := httptest.NewRecorder()
	authed(handleLogout(revocations, newFakeRefreshTokens(), false)).ServeHTTP(logoutRec, logoutReq)
	require.Equal(t, http.StatusNoContent, logoutRec.Code)

	after := call()
	assert.Equal(t, http.StatusUnauthorized, after.Code, "the same token must now be rejected")
	assert.Equal(t, "invalid token", errorBody(t, after))
}

// TestHandleLogin_SuccessesDoNotUseIPBudget replays a shift start: thirty
// drivers behind one depot address all log in correctly within a minute. Only
// failed attempts may count toward the per-IP limit.
func TestHandleLogin_SuccessesDoNotUseIPBudget(t *testing.T) {
	store := &mockUserStore{user: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}
	limiter := NewLoginRateLimiter()
	defer limiter.Stop()
	handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, limiter, false)

	for i := range 30 {
		w := postLogin(handler, "driver@test.com", "password")
		require.Equal(t, http.StatusOK, w.Code, "successful login %d from one address was refused", i+1)
	}

	// Failures still count: the address is refused once they reach the limit.
	for i := range loginIPLimit {
		limiter.Allow("192.0.2.1", "nobody-"+strconv.Itoa(i)+"@test.com")
	}
	assert.False(t, limiter.Allow("192.0.2.1", "next@test.com"))
}

// TestRequireAuth_RejectsTokenOfDeactivatedOrDeletedUser: deactivating or
// deleting a driver stops their existing access token at once, not when it
// expires up to a day later.
func TestRequireAuth_RejectsTokenOfDeactivatedOrDeletedUser(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "dismissed@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	revocations := newFakeRevocations()
	revocations.inactive = map[int64]bool{5: true} // the fake's view of both cases

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	requireAuth(testSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
	assert.False(t, reached)
}

func TestRequireAuth_UserCheckErrorFailsClosed(t *testing.T) {
	token, err := generateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)
	revocations := newFakeRevocations()
	revocations.userErr = errors.New("database unavailable")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	requireAuth(testSecret, revocations)(dummyHandler()).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestRequireAuth_RejectsStaffTokenWithoutIat: whether a deactivation or role
// change has ended a token is decided by its iat, so a staff token without one
// is refused on both token paths.
// Not safe for t.Parallel(); uses global logger.
func TestRequireAuth_RejectsStaffTokenWithoutIat(t *testing.T) {
	sign := func(claims jwt.MapClaims) string {
		tokenStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(testSecret)
		require.NoError(t, err)
		return tokenStr
	}
	claims := jwt.MapClaims{
		"sub":   "1",
		"email": "admin@test.com",
		"role":  model.RoleAdmin,
		"jti":   "0123456789abcdef0123456789abcdef",
		"exp":   time.Now().Add(time.Hour).Unix(),
		"iss":   "vehicle-positions-api",
	}
	withoutIat := sign(claims)
	claims["iat"] = time.Now().Unix()
	withIat := sign(claims)

	t.Run("header", func(t *testing.T) {
		logs := captureLogs(t)
		serve := func(token string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			requireAuth(testSecret, newFakeRevocations())(dummyHandler()).ServeHTTP(w, req)
			return w
		}

		require.Equal(t, http.StatusOK, serve(withIat).Code, "the same token with an iat is accepted")

		w := serve(withoutIat)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, "invalid token", decodeError(t, w))
		assert.Contains(t, logs.String(), "rejected staff token without iat")
	})

	t.Run("admin cookie", func(t *testing.T) {
		cookieAccepted := func(token string) bool {
			req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
			_, ok := adminClaimsFromCookie(req, testSecret, newFakeRevocations())
			return ok
		}
		require.True(t, cookieAccepted(withIat), "the same cookie with an iat is accepted")
		assert.False(t, cookieAccepted(withoutIat), "the admin UI must refuse the same token")
	})
}

// TestTokenIssuedAt: a token says to the microsecond when it was issued, and one
// from a server that did not yet say so counts as issued as its second began.
func TestTokenIssuedAt(t *testing.T) {
	at := time.Date(2026, 11, 25, 12, 30, 15, 123_456_789, time.UTC)
	token, err := generateJWTIssuedAt(&model.User{ID: 1, Email: "a@test.com", Role: model.RoleDriver}, testSecret, time.Hour, time.Now().Truncate(time.Second).Add(123_456_789*time.Nanosecond))
	require.NoError(t, err)
	claims, err := parseSessionToken(token, testSecret)
	require.NoError(t, err)
	issued, ok := tokenIssuedAt(claims)
	require.True(t, ok)
	assert.Equal(t, 123_456*time.Microsecond, issued.Sub(issued.Truncate(time.Second)))
	iat, err := claims.GetIssuedAt()
	require.NoError(t, err)
	assert.True(t, iat.Time.Equal(issued.Truncate(time.Second)), "iat stays whole seconds")

	issued, ok = tokenIssuedAt(jwt.MapClaims{"iat": float64(at.Unix())})
	require.True(t, ok)
	assert.True(t, issued.Equal(at.Truncate(time.Second)))
	_, ok = tokenIssuedAt(jwt.MapClaims{})
	assert.False(t, ok)
	issued, ok = tokenIssuedAt(jwt.MapClaims{"iat": float64(at.Unix()), issuedAtClaim: "soon"})
	require.True(t, ok)
	assert.True(t, issued.Equal(at.Truncate(time.Second)), "a claim that isn't a number is not read")
}
