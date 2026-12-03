package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A driver signs in with the email typed in another case than it was entered.
func TestLogin_EmailInAnotherCase(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.CleanupTestUsers(t, store, "jane.doe@agency.org")
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, "jane.doe@agency.org") })
	_, err := store.CreateUser(ctx, "Jane", "Jane.Doe@Agency.org", "jane-pass-123", model.RoleDriver)
	require.NoError(t, err)

	limiter := auth.NewLoginRateLimiter()
	t.Cleanup(limiter.Stop)
	h := auth.HandleLogin(store, store, noFailedSignIns{}, authtest.TestSecret, authtest.TestTTLs, limiter, false)
	for _, email := range []string{"Jane.Doe@Agency.org", "JANE.DOE@AGENCY.ORG", "jane.doe@agency.org"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"`+email+`","password":"jane-pass-123"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", email, w.Body.String())
		var resp auth.LoginResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
		assert.NotEmpty(t, resp.Token, email)
	}
}
