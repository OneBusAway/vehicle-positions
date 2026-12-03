package auth_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRequireAdmin_NamesTheAuditActor checks the JSON API's admin gate hands
// the admin and their address to the handler behind it, which is how every
// admin change made through the API is recorded against them.
func TestRequireAdmin_NamesTheAuditActor(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 7, Email: "ops@example.org", Role: model.RoleAdmin}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	next := &authtest.ActorRecorder{}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/vehicles/v1", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Forwarded-For", "198.51.100.9")
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(true)(next)).ServeHTTP(w, req)

	require.True(t, next.Called)
	assert.Equal(t, audit.AuditActor{UserID: 7, Email: "ops@example.org", IP: "198.51.100.9"}, next.Actor)
}

// TestRequireAdmin_RefusesAnActorThatIsNoUser checks a request whose claims
// name no user id is refused rather than recorded against no one.
// auth.RequireAuth refuses such a token first, so this is a token that came
// some other way.
func TestRequireAdmin_RefusesAnActorThatIsNoUser(t *testing.T) {
	next := &authtest.ActorRecorder{}
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/admin/vehicles/v1", nil)
	req = req.WithContext(auth.ContextWithClaims(req.Context(), jwt.MapClaims{"sub": "ops", "role": model.RoleAdmin}))
	w := httptest.NewRecorder()

	auth.RequireAdmin(false)(next).ServeHTTP(w, req)

	assert.False(t, next.Called)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.JSONEq(t, `{"error":"unauthorized"}`, w.Body.String())
}
