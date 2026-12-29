package auth_test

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
	"strings"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/httpx"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// noFailedSignIns notes no failed sign-in, for the tests that are not about
// the audit log's record of them.
type noFailedSignIns struct{}

func (noFailedSignIns) NoteFailedSignIn(*model.User, string, string) {}

func TestHandleLogin_Success(t *testing.T) {
	store := &authtest.MockUserStore{User: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}

	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(handler, "driver@test.com", "password")

	assert.Equal(t, http.StatusOK, w.Code)

	var resp auth.LoginResponse
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.NotEmpty(t, resp.Token)
}

// loginTestUser is an active driver whose password is "password".
func loginTestUser() *authtest.MockUserStore {
	return &authtest.MockUserStore{User: &model.User{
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
	handler := auth.HandleLogin(loginTestUser(), authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(handler, "driver@test.com", "password")

	require.Equal(t, http.StatusOK, w.Code)
	resp := authtest.DecodeTokens(t, w)

	require.NotEmpty(t, resp.AccessToken)
	require.NotEmpty(t, resp.Token)
	assert.Equal(t, resp.AccessToken, resp.Token, "the deprecated alias must carry the access token verbatim")
	assert.Equal(t, int(auth.DefaultAccessTokenTTL.Seconds()), resp.ExpiresIn)
}

// TestLoginResponse_BackwardCompatibleJSON guards clients this repo cannot
// test: tools an agency wrote itself, and older app releases, that still read
// the deprecated `token` field the README promises to keep. The apps and the
// simulator in this repo read access_token, so none of their tests would
// notice the field going. It asserts on raw JSON rather than the struct,
// because the struct is exactly what a refactor dropping the field would
// change.
func TestLoginResponse_BackwardCompatibleJSON(t *testing.T) {
	handler := auth.HandleLogin(loginTestUser(), authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(handler, "driver@test.com", "password")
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
	refreshTokens := authtest.NewFakeRefreshTokens()
	handler := auth.HandleLogin(loginTestUser(), refreshTokens, noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)

	w := authtest.PostLogin(handler, "driver@test.com", "password")
	require.Equal(t, http.StatusOK, w.Code)
	resp := authtest.DecodeTokens(t, w)

	require.NotEmpty(t, resp.RefreshToken)
	assert.Equal(t, 1, refreshTokens.CreateCalls, "login must store exactly one refresh token")

	stored, err := refreshTokens.GetRefreshToken(context.Background(), store.HashOpaqueToken(resp.RefreshToken))
	require.NoError(t, err, "the stored row must be findable by the hash of the returned token")
	assert.Equal(t, int64(1), stored.UserID)
	assert.Nil(t, stored.UsedAt)
	assert.WithinDuration(t, time.Now().Add(auth.DefaultRefreshTokenTTL), stored.ExpiresAt, time.Minute)

	_, err = refreshTokens.GetRefreshToken(context.Background(), resp.RefreshToken)
	assert.ErrorIs(t, err, store.ErrRefreshTokenNotFound, "the token itself must never be stored, only its hash")
}

// TestHandleLogin_RefreshTokenStoreError covers review item 4 on #62: the
// path where the refresh token cannot be persisted was untested. Handing back
// an access token with no way to renew it is worse than a failed login the
// client can retry.
func TestHandleLogin_RefreshTokenStoreError(t *testing.T) {
	refreshTokens := authtest.NewFakeRefreshTokens()
	refreshTokens.CreateErr = errors.New("database unavailable")
	handler := auth.HandleLogin(loginTestUser(), refreshTokens, noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)

	w := authtest.PostLogin(handler, "driver@test.com", "password")

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
}

func TestHandleLogin_WrongPassword(t *testing.T) {
	store := &authtest.MockUserStore{User: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}

	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(handler, "driver@test.com", "wrongpassword")

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "invalid email or password", resp["error"])
}

func TestHandleLogin_DeactivatedUser(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	require.NoError(t, err)
	store := &authtest.MockUserStore{User: &model.User{
		ID:           7,
		Email:        "gone@test.com",
		PasswordHash: string(hash),
		Role:         "driver",
		Active:       false,
	}}

	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(handler, "gone@test.com", "password123")

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	err = json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "invalid email or password", resp["error"])
}

func TestHandleLogin_UserNotFound(t *testing.T) {
	store := &authtest.MockUserStore{Err: store.ErrUserNotFound}

	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(handler, "nobody@test.com", "password")

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestHandleLogin_MissingFields(t *testing.T) {
	store := &authtest.MockUserStore{}
	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)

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
			w := authtest.PostLogin(handler, tc.email, tc.password)
			assert.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

// TestHandleLogin_RateLimited verifies the limiter is checked before the
// store is touched: once the per-email window is exhausted, further attempts
// get 429 even against a store that would otherwise succeed.
func TestHandleLogin_RateLimited(t *testing.T) {
	store := &authtest.MockUserStore{User: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}
	limiter := auth.NewLoginRateLimiter()
	defer limiter.Stop()

	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, limiter, false)

	for range auth.LoginEmailLimit {
		w := authtest.PostLogin(handler, "driver@test.com", "wrongpassword")
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	}

	w := authtest.PostLogin(handler, "driver@test.com", "password")
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "60", w.Header().Get("Retry-After"), "the window starts over within a minute")

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "too many attempts", resp["error"])
}

func TestHandleLogin_InvalidJSON(t *testing.T) {
	store := &authtest.MockUserStore{}
	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)

	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader([]byte("{bad json")))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// Login reads its body as strictly as the other JSON endpoints, password
// change among them.
func TestHandleLogin_DecodesLikeTheOtherEndpoints(t *testing.T) {
	handler := auth.HandleLogin(loginTestUser(), authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	valid := `{"email":"driver@test.com","password":"password"}`

	tests := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantError   string
	}{
		{"an unknown field", "application/json", `{"email":"driver@test.com","password":"password","extra":1}`, http.StatusBadRequest, `invalid JSON: json: unknown field "extra"`},
		{"a second object", "application/json", valid + `{}`, http.StatusBadRequest, "invalid JSON: request body must contain a single JSON object and no trailing data"},
		{"no Content-Type", "", valid, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"a form", "application/x-www-form-urlencoded", valid, http.StatusUnsupportedMediaType, "Content-Type must be application/json"},
		{"a body over 8 KiB", "application/json", `{"email":"driver@test.com","password":"` + strings.Repeat("p", 8<<10) + `"}`, http.StatusRequestEntityTooLarge, "request body too large"},
		{"JSON with a charset", "application/json; charset=utf-8", valid, http.StatusOK, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(tc.body))
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			w := httptest.NewRecorder()
			handler(w, req)

			require.Equal(t, tc.wantStatus, w.Code, w.Body.String())
			if tc.wantError != "" {
				assert.Equal(t, tc.wantError, errorBody(t, w))
			}
		})
	}
}

// TestHandleLogin_LongestEmailFits: the longest email a user can be saved with
// can sign in, with the longest password and every character of the email in
// the longest form JSON has.
func TestHandleLogin_LongestEmailFits(t *testing.T) {
	const domain = "@example.com"
	local := httpx.MaxFieldLength - len(domain)
	password := strings.Repeat("p", 72)
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	require.NoError(t, err)
	users := &authtest.MockUserStore{User: &model.User{ID: 1, Email: strings.Repeat("🚌", local) + domain, PasswordHash: string(hash), Role: "driver", Active: true}}
	handler := auth.HandleLogin(users, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)

	body := `{"email":"` + strings.Repeat(`\ud83d\ude8c`, local) + domain + `","password":"` + password + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)

	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

func TestRequireAuth_MissingHeader(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	w := httptest.NewRecorder()

	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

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

			auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

			assert.Equal(t, http.StatusUnauthorized, w.Code)
		})
	}
}

func TestRequireAuth_InvalidToken(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer notavalidtoken")
	w := httptest.NewRecorder()

	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireAuth_ExpiredToken(t *testing.T) {
	claims := jwt.MapClaims{
		"sub": 1,
		"exp": time.Now().Add(-1 * time.Hour).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenStr, _ := token.SignedString(authtest.TestSecret)

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	rr := httptest.NewRecorder()

	middleware := auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())
	handler := middleware(authtest.DummyHandler())

	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestRequireAuth_ValidToken(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := r.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
		if !ok {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		assert.Equal(t, "driver@test.com", claims["email"])
		w.WriteHeader(http.StatusOK)
	})

	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(handler).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireAuthCookieFallback(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 3, Email: "admin@test.com", Role: "admin", Active: true}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	h := auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(next)

	t.Run("cookie only → 200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	})
	t.Run("invalid bearer + valid cookie → 401, no fallback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Bearer garbage")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
	t.Run("malformed header + valid cookie → 401, no fallback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Authorization", "Basic abc")
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
	t.Run("bad cookie only → 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "garbage"})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
}

func TestGenerateJWT_Claims(t *testing.T) {
	user := &model.User{ID: 42, Email: "driver@transit.com", Role: "driver"}

	tokenStr, err := authtest.GenerateJWT(user, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
		return authtest.TestSecret, nil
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
	tokenStr, _ := authtest.GenerateJWT(user, wrongSecret, auth.DefaultAccessTokenTTL)

	req := httptest.NewRequest("POST", "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	rr := httptest.NewRecorder()

	middleware := auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())
	handler := middleware(authtest.DummyHandler())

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

	middleware := auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())
	handler := middleware(authtest.DummyHandler())

	handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code)
}

func TestRequireAdmin_AdminAllowed(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "admin@test.com", Role: "admin"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	var receivedRole string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := r.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
		require.True(t, ok)
		receivedRole, _ = claims["role"].(string)
		w.WriteHeader(http.StatusOK)
	})

	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(false)(handler)).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "admin", receivedRole)
}

func TestRequireAdmin_DriverDenied(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 2, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(false)(authtest.DummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)

	var resp map[string]string
	err = json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "admin access required", resp["error"])
}

func TestRequireAdmin_MissingClaims(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()

	auth.RequireAdmin(false)(authtest.DummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)

	var resp map[string]string
	err := json.NewDecoder(w.Body).Decode(&resp)
	require.NoError(t, err)
	assert.Equal(t, "unauthorized", resp["error"])
}

func TestRequireAdmin_EmptyRole(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 3, Email: "empty@test.com", Role: ""}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	// Over the real chain auth.RequireAuth now rejects any role outside the
	// staff roles at the door, so the token never reaches auth.RequireAdmin.
	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(false)(authtest.DummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "forbidden", errorBody(t, w))

	// auth.RequireAdmin itself still denies an empty role when reached directly.
	w = httptest.NewRecorder()
	req = req.WithContext(auth.ContextWithClaims(req.Context(), jwt.MapClaims{"sub": "3", "role": ""}))
	auth.RequireAdmin(false)(authtest.DummyHandler()).ServeHTTP(w, req)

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
	tokenStr, err := token.SignedString(authtest.TestSecret)
	require.NoError(t, err)

	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	w := httptest.NewRecorder()

	// A non-string role reads as "" to auth.RequireAuth's role check, so the
	// request is denied at the door before auth.RequireAdmin runs.
	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(false)(authtest.DummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "forbidden", errorBody(t, w))

	// auth.RequireAdmin itself still denies a non-string role when reached
	// directly.
	w = httptest.NewRecorder()
	req = req.WithContext(auth.ContextWithClaims(req.Context(), claims))
	auth.RequireAdmin(false)(authtest.DummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "admin access required", errorBody(t, w))
}

func TestRequireAdmin_NoAuthHeader(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/admin/status", nil)
	w := httptest.NewRecorder()

	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(false)(authtest.DummyHandler())).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireAuth_RejectsRiderRole(t *testing.T) {
	riderTok, _ := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	called := false
	h := auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("Authorization", "Bearer "+riderTok)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, called)
	assert.Equal(t, "forbidden", errorBody(t, w))
}

// errorBody decodes a JSON error response and returns its "error" field.
func errorBody(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]string
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	return resp["error"]
}

func TestGenerateJWT_IncludesJti(t *testing.T) {
	tokenStr, err := authtest.GenerateJWT(&model.User{ID: 7, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	claims, err := auth.ParseSessionToken(tokenStr, authtest.TestSecret)
	require.NoError(t, err)

	jti, ok := claims["jti"].(string)
	require.True(t, ok, "jti must be present and a string")
	assert.NotEmpty(t, jti)
	assert.Len(t, jti, 32, "128 random bits, hex-encoded")
}

func TestGenerateJWT_JtiIsUnique(t *testing.T) {
	user := &model.User{ID: 7, Email: "driver@test.com", Role: "driver"}

	first, err := authtest.GenerateJWT(user, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	second, err := authtest.GenerateJWT(user, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	assert.NotEqual(t, authtest.JtiOf(t, first), authtest.JtiOf(t, second),
		"each token needs its own identifier, or revoking one revokes them all")
}

func TestRequireAuth_RejectsRevokedToken(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	revocations.Revoked[authtest.JtiOf(t, token)] = struct{}{}

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w),
		"a revoked token must be indistinguishable from a malformed one")
	assert.False(t, reached, "the downstream handler must not run")
}

func TestRequireAuth_AllowsUnrevokedToken(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	// A different token is revoked: the check must be per-jti, not per-user.
	other, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	revocations := authtest.NewFakeRevocations()
	revocations.Revoked[authtest.JtiOf(t, other)] = struct{}{}

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		claims, ok := r.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
		require.True(t, ok, "claims must reach the downstream handler")
		assert.Equal(t, authtest.JtiOf(t, token), claims["jti"])
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.True(t, reached, "the downstream handler must run")
}

func TestRequireRider_RejectsTokenWithoutJti(t *testing.T) {
	claims := jwt.MapClaims{
		"sub":  "rider-1",
		"role": model.RoleRider,
		"exp":  time.Now().Add(time.Hour).Unix(),
		"iat":  time.Now().Unix(),
		"iss":  "vehicle-positions-api",
	}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(authtest.TestSecret)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/rider/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	auth.RequireRider(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
}

func TestRequireRider_RejectsRevokedToken(t *testing.T) {
	tok, err := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	revocations.Revoked[authtest.JtiOf(t, tok)] = struct{}{}

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/rider/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	auth.RequireRider(authtest.TestSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
	assert.False(t, reached, "the downstream handler must not run")
}

func TestRequireAuth_CheckerErrorFailsClosed(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 1, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	revocations.Err = errors.New("database unavailable")

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, revocations)(next).ServeHTTP(w, req)

	assert.NotEqual(t, http.StatusOK, w.Code, "an undecidable revocation check must not allow the request")
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
	assert.False(t, reached, "the downstream handler must not run")
}

// TestRequireAuth_RejectsTokenWithoutExp pins the tightened
// auth.ParseSessionToken: a signed token with no exp is not one
// authtest.GenerateJWT issued, and a revocation row could not record an expiry
// for it.
func TestRequireAuth_RejectsTokenWithoutExp(t *testing.T) {
	claims := jwt.MapClaims{
		"sub":   "1",
		"email": "driver@test.com",
		"role":  "driver",
		"jti":   "abc123",
		"iat":   time.Now().Unix(),
		"iss":   "vehicle-positions-api",
	}
	tokenStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(authtest.TestSecret)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
}

// TestRequireAuthCookiePath_RejectsRevokedToken is the divergence guard for
// auth.RequireAuth's cookie fallback: the admin UI's vp_session cookie carries
// the same JWT as the Authorization header, so revocation must be enforced no
// matter which one delivers it.
func TestRequireAuthCookiePath_RejectsRevokedToken(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 3, Email: "admin@test.com", Role: "admin", Active: true}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	revocations.Revoked[authtest.JtiOf(t, token)] = struct{}{}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, revocations)(authtest.DummyHandler()).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
}

func TestHandleLogout_Returns204(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	auth.HandleLogout(authtest.NewFakeRevocations(), authtest.NewFakeRefreshTokens(), false)(w, authtest.LogoutRequest(t, token))

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Empty(t, w.Body.String(), "204 means no body")
}

func TestHandleLogout_RevokesCallerToken(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	w := httptest.NewRecorder()
	auth.HandleLogout(revocations, authtest.NewFakeRefreshTokens(), false)(w, authtest.LogoutRequest(t, token))

	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Contains(t, revocations.Revoked, authtest.JtiOf(t, token), "the caller's own jti must be revoked")
	assert.Equal(t, int64(5), revocations.LastUserID, "user_id comes from the string sub claim")
	assert.WithinDuration(t, time.Now().Add(auth.DefaultAccessTokenTTL), revocations.LastExpiresAt, time.Minute,
		"expires_at must be the token's own exp")
}

// TestHandleLogout_Idempotent covers the handler and store contract: a repeat
// logout must not error. End to end the second call actually gets a 401,
// because auth.RequireAuth rejects the now-revoked token before the handler
// runs — the idempotency that matters is the store's ON CONFLICT DO NOTHING.
func TestHandleLogout_Idempotent(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		auth.HandleLogout(revocations, authtest.NewFakeRefreshTokens(), false)(w, authtest.LogoutRequest(t, token))
		assert.Equal(t, http.StatusNoContent, w.Code, "a repeat logout must not error")
	}
	assert.Equal(t, 2, revocations.RevokeCalls, "both calls reach the store; the store deduplicates")
}

// TestHandleLogout_DeletesRefreshTokens pins the half of logout that
// revocation alone does not cover: a revoked access token is worthless if the
// caller can trade a surviving refresh token for a new one.
func TestHandleLogout_DeletesRefreshTokens(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	refreshTokens := authtest.NewFakeRefreshTokens()
	kept := storeRefreshToken(t, refreshTokens, 6, time.Now().Add(auth.DefaultRefreshTokenTTL))
	revoked := storeRefreshToken(t, refreshTokens, 5, time.Now().Add(auth.DefaultRefreshTokenTTL))

	w := httptest.NewRecorder()
	auth.HandleLogout(authtest.NewFakeRevocations(), refreshTokens, false)(w, authtest.LogoutRequest(t, token))

	require.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []int64{5}, refreshTokens.DeletedUsers, "only the caller's tokens may be deleted")

	_, err = refreshTokens.GetRefreshToken(context.Background(), store.HashOpaqueToken(revoked))
	assert.ErrorIs(t, err, store.ErrRefreshTokenNotFound, "the caller's refresh token must be gone")

	_, err = refreshTokens.GetRefreshToken(context.Background(), store.HashOpaqueToken(kept))
	assert.NoError(t, err, "another user's refresh token must survive")
}

// Not safe for t.Parallel(); uses global logger.
func TestHandleLogout_RefreshTokenDeleteError(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	refreshTokens := authtest.NewFakeRefreshTokens()
	refreshTokens.DeleteErr = errors.New("database unavailable")
	revocations := authtest.NewFakeRevocations()

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := httptest.NewRecorder()
	auth.HandleLogout(revocations, refreshTokens, false)(w, authtest.LogoutRequest(t, token))

	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Equal(t, "internal server error", errorBody(t, w))
	assert.Contains(t, logs.String(), "failed to delete refresh tokens")
	assert.Zero(t, revocations.RevokeCalls,
		"a logout that could not clear refresh tokens must report failure rather than half-finish")
}

func TestHandleLogout_MissingClaims(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
	w := httptest.NewRecorder()
	auth.HandleLogout(authtest.NewFakeRevocations(), authtest.NewFakeRefreshTokens(), false)(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "unauthorized", errorBody(t, w))
}

// Not safe for t.Parallel(); uses global logger.
func TestHandleLogout_StoreError(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	revocations := authtest.NewFakeRevocations()
	revocations.Err = errors.New("database unavailable")

	var logs bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(original) })

	w := httptest.NewRecorder()
	auth.HandleLogout(revocations, authtest.NewFakeRefreshTokens(), false)(w, authtest.LogoutRequest(t, token))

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
	users := &authtest.MockUserStore{User: &model.User{
		ID:           11,
		Email:        "driver@test.com",
		PasswordHash: string(hash),
		Role:         "driver",
		Active:       true,
	}}
	revocations := authtest.NewFakeRevocations()

	login := auth.HandleLogin(users, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, nil, false)
	w := authtest.PostLogin(login, "driver@test.com", "password")
	require.Equal(t, http.StatusOK, w.Code)
	var loginResp auth.LoginResponse
	require.NoError(t, json.NewDecoder(w.Body).Decode(&loginResp))
	require.NotEmpty(t, loginResp.Token)

	authed := auth.RequireAuth(authtest.TestSecret, revocations)
	protected := authed(authtest.DummyHandler())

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
	authed(auth.HandleLogout(revocations, authtest.NewFakeRefreshTokens(), false)).ServeHTTP(logoutRec, logoutReq)
	require.Equal(t, http.StatusNoContent, logoutRec.Code)

	after := call()
	assert.Equal(t, http.StatusUnauthorized, after.Code, "the same token must now be rejected")
	assert.Equal(t, "invalid token", errorBody(t, after))
}

// TestHandleLogin_SuccessesDoNotUseIPBudget replays a shift start: thirty
// drivers behind one depot address all log in correctly within a minute. Only
// failed attempts may count toward the per-IP limit.
func TestHandleLogin_SuccessesDoNotUseIPBudget(t *testing.T) {
	store := &authtest.MockUserStore{User: &model.User{
		ID:           1,
		Email:        "driver@test.com",
		PasswordHash: "$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		Role:         "driver",
		Active:       true,
	}}
	limiter := auth.NewLoginRateLimiter()
	defer limiter.Stop()
	handler := auth.HandleLogin(store, authtest.NewFakeRefreshTokens(), noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, limiter, false)

	for i := range 30 {
		w := authtest.PostLogin(handler, "driver@test.com", "password")
		require.Equal(t, http.StatusOK, w.Code, "successful login %d from one address was refused", i+1)
	}

	// Failures still count: the address is refused once they reach the limit.
	for i := range auth.LoginIPLimit {
		limiter.Allow("192.0.2.1", "nobody-"+strconv.Itoa(i)+"@test.com")
	}
	assert.False(t, limiter.Allow("192.0.2.1", "next@test.com"))
}

// TestRequireAuth_RejectsTokenOfDeactivatedOrDeletedUser: deactivating or
// deleting a driver stops their existing access token at once, not when it
// expires up to a day later.
func TestRequireAuth_RejectsTokenOfDeactivatedOrDeletedUser(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "dismissed@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	revocations := authtest.NewFakeRevocations()
	revocations.Inactive = map[int64]bool{5: true} // the fake's view of both cases

	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, revocations)(next).ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, "invalid token", errorBody(t, w))
	assert.False(t, reached)
}

func TestRequireAuth_UserCheckErrorFailsClosed(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 5, Email: "driver@test.com", Role: "driver"}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	revocations := authtest.NewFakeRevocations()
	revocations.UserErr = errors.New("database unavailable")

	req := httptest.NewRequest(http.MethodPost, "/api/v1/locations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, revocations)(authtest.DummyHandler()).ServeHTTP(w, req)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

// TestTokenIssuedAt: a token says to the microsecond when it was issued, and one
// from a server that did not yet say so counts as issued as its second began.
func TestTokenIssuedAt(t *testing.T) {
	at := time.Date(2026, 11, 25, 12, 30, 15, 123_456_789, time.UTC)
	token, err := auth.GenerateJWTIssuedAt(&model.User{ID: 1, Email: "a@test.com", Role: model.RoleDriver}, authtest.TestSecret, time.Hour, time.Now().Truncate(time.Second).Add(123_456_789*time.Nanosecond))
	require.NoError(t, err)
	claims, err := auth.ParseSessionToken(token, authtest.TestSecret)
	require.NoError(t, err)
	issued, ok := auth.TokenIssuedAt(claims)
	require.True(t, ok)
	assert.Equal(t, 123_456*time.Microsecond, issued.Sub(issued.Truncate(time.Second)))
	iat, err := claims.GetIssuedAt()
	require.NoError(t, err)
	assert.True(t, iat.Time.Equal(issued.Truncate(time.Second)), "iat stays whole seconds")

	issued, ok = auth.TokenIssuedAt(jwt.MapClaims{"iat": float64(at.Unix())})
	require.True(t, ok)
	assert.True(t, issued.Equal(at.Truncate(time.Second)))
	_, ok = auth.TokenIssuedAt(jwt.MapClaims{})
	assert.False(t, ok)
	issued, ok = auth.TokenIssuedAt(jwt.MapClaims{"iat": float64(at.Unix()), auth.IssuedAtClaim: "soon"})
	require.True(t, ok)
	assert.True(t, issued.Equal(at.Truncate(time.Second)), "a claim that isn't a number is not read")
}
