package auth_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/audit"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRequireAdmin_Viewer: a viewer's read reaches the handler with its
// claims and an actor on the context, and every other method is refused
// before the handler runs.
func TestRequireAdmin_Viewer(t *testing.T) {
	token, err := authtest.GenerateJWT(&model.User{ID: 7, Email: "viewer@test.com", Role: model.RoleViewer}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			var reached *http.Request
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = r; w.WriteHeader(http.StatusOK) })
			req := httptest.NewRequest(method, "/api/v1/admin/vehicles", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			auth.RequireAuth(authtest.TestSecret, authtest.NewFakeRevocations())(auth.RequireAdmin(false)(next)).ServeHTTP(w, req)

			if method == http.MethodGet || method == http.MethodHead {
				require.Equal(t, http.StatusOK, w.Code)
				require.NotNil(t, reached)
				claims, _ := reached.Context().Value(auth.ClaimsKey).(jwt.MapClaims)
				assert.Equal(t, model.RoleViewer, claims["role"])
				actor, ok := reached.Context().Value(audit.AuditActorKey).(audit.AuditActor)
				require.True(t, ok)
				assert.Equal(t, int64(7), actor.UserID)
				return
			}
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Equal(t, "admin access required", errorBody(t, w))
			assert.Nil(t, reached, "a viewer's change must not reach the handler")
		})
	}
}

// TestRequireDriverAPI_RefusesAViewer: the driver app's door admits drivers
// and admins, as auth.RequireAuth always has, and refuses a viewer and a rider.
func TestRequireDriverAPI_RefusesAViewer(t *testing.T) {
	riderTok, err := auth.GenerateRiderJWT("rider-1", authtest.TestSecret, time.Hour)
	require.NoError(t, err)
	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"driver", authtest.TokenFor(t, model.RoleDriver), http.StatusOK},
		{"admin", authtest.TokenFor(t, model.RoleAdmin), http.StatusOK},
		{"viewer", authtest.TokenFor(t, model.RoleViewer), http.StatusForbidden},
		{"rider", riderTok, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/trips/start", nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			w := httptest.NewRecorder()
			auth.RequireDriverAPI(authtest.TestSecret, authtest.NewFakeRevocations())(authtest.DummyHandler()).ServeHTTP(w, req)
			assert.Equal(t, tc.want, w.Code)
			if tc.want == http.StatusForbidden {
				assert.Equal(t, "forbidden", errorBody(t, w))
			}
		})
	}
}
