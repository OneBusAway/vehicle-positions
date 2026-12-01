package audit

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/OneBusAway/vehicle-positions/internal/model"
)

func TestWithAuditActor(t *testing.T) {
	claims := jwt.MapClaims{"sub": "7", "email": "ops@example.org", "role": model.RoleAdmin}
	tests := []struct {
		name       string
		trustProxy bool
		wantIP     string
	}{
		{"the connection's address", false, "203.0.113.5"},
		{"the last proxy hop when proxy headers are trusted", true, "198.51.100.2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/admin/vehicles", nil)
			req.RemoteAddr = "203.0.113.5:4100"
			req.Header.Set("X-Forwarded-For", "198.51.100.1, 198.51.100.2")

			got, err := WithAuditActor(req, claims, tc.trustProxy)
			require.NoError(t, err)

			actor, ok := got.Context().Value(AuditActorKey).(AuditActor)
			require.True(t, ok)
			assert.Equal(t, AuditActor{UserID: 7, Email: "ops@example.org", IP: tc.wantIP}, actor)
		})
	}

	t.Run("a subject that is not a user id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/admin/vehicles", nil)
		_, err := WithAuditActor(req, jwt.MapClaims{"sub": "ops", "role": model.RoleAdmin}, false)
		require.ErrorContains(t, err, `token subject "ops" is not a user id`)
	})
}
