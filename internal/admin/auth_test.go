package admin

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signedWithoutJti signs a token shaped like authtest.GenerateJWT's output
// minus the jti claim, as tokens issued before revocation existed were.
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
	tokenStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(authtest.TestSecret)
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
			auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)

			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Equal(t, "invalid token", apitest.DecodeError(t, w))
			assert.Contains(t, logs.String(), "rejected staff token without jti")
		})
	}

	t.Run("admin cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: signedWithoutJti(t, model.RoleAdmin)})
		_, ok := adminClaimsFromCookie(req, authtest.TestSecret, authtest.NewFakeRevocations())
		assert.False(t, ok, "the admin UI must refuse the same token")
	})
}

// TestRequireAuth_RejectsStaffTokenWithoutIat: whether a deactivation or role
// change has ended a token is decided by its iat, so a staff token without one
// is refused on both token paths.
// Not safe for t.Parallel(); uses global logger.
func TestRequireAuth_RejectsStaffTokenWithoutIat(t *testing.T) {
	sign := func(claims jwt.MapClaims) string {
		tokenStr, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(authtest.TestSecret)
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
			auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)
			return w
		}

		require.Equal(t, http.StatusOK, serve(withIat).Code, "the same token with an iat is accepted")

		w := serve(withoutIat)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, "invalid token", apitest.DecodeError(t, w))
		assert.Contains(t, logs.String(), "rejected staff token without iat")
	})

	t.Run("admin cookie", func(t *testing.T) {
		cookieAccepted := func(token string) bool {
			req := httptest.NewRequest(http.MethodGet, "/admin/dashboard", nil)
			req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
			_, ok := adminClaimsFromCookie(req, authtest.TestSecret, authtest.NewFakeRevocations())
			return ok
		}
		require.True(t, cookieAccepted(withIat), "the same cookie with an iat is accepted")
		assert.False(t, cookieAccepted(withoutIat), "the admin UI must refuse the same token")
	})
}
