package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OneBusAway/vehicle-positions/internal/admin/admintest"
	"github.com/OneBusAway/vehicle-positions/internal/api/apitest"
	"github.com/OneBusAway/vehicle-positions/internal/auth"
	"github.com/OneBusAway/vehicle-positions/internal/auth/authtest"
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDemotedAdmin_LosesAdminAccessAtOnce: an admin demoted to driver keeps
// the token issued while they were an admin, and it must stop opening admin
// routes and admin pages now, not when it expires up to a day later.
func TestDemotedAdmin_LosesAdminAccessAtOnce(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	email := storetest.UniqueEmail(t)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Demoted Admin", email, "password123", model.RoleAdmin)
	require.NoError(t, err)
	token, err := authtest.GenerateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)

	_, err = store.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleDriver)
	require.NoError(t, err)

	t.Run("API", func(t *testing.T) {
		reached := false
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		auth.RequireAuth(authtest.TestSecret, store)(auth.RequireAdmin(false)(next)).ServeHTTP(w, req)

		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, "invalid token", apitest.DecodeError(t, w))
		assert.False(t, reached)
	})

	t.Run("admin UI", func(t *testing.T) {
		reached := false
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
		req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
		w := httptest.NewRecorder()
		requireAdminPage(authtest.TestSecret, store, false)(next).ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, admintest.LoginLocation(http.MethodGet, "/admin/users"), w.Header().Get("Location"))
		assert.False(t, reached)
	})
}

// adminPageReached reports whether a request carrying token as the admin UI's
// session cookie gets past requireAdminPage.
func adminPageReached(t *testing.T, store *store.Store, token string) bool {
	t.Helper()
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: token})
	requireAdminPage(authtest.TestSecret, store, false)(next).ServeHTTP(httptest.NewRecorder(), req)
	return reached
}

// staffBearerStatus returns the status auth.RequireAuth answers a bearer token
// with.
func staffBearerStatus(t *testing.T, store *store.Store, token string) int {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	auth.RequireAuth(authtest.TestSecret, store)(next).ServeHTTP(w, req)
	return w.Code
}

// TestReactivation_DoesNotReviveEndedSessions: the README says deactivating a
// user ends the access tokens and admin UI session cookies already issued to
// them, and the operator manual calls it the response to a stolen phone.
// Reactivating the account must not hand those sessions back.
func TestReactivation_DoesNotReviveEndedSessions(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	email := storetest.UniqueEmail(t)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Stolen Laptop", email, "password123", model.RoleAdmin)
	require.NoError(t, err)

	// A browser session and an API token issued before the deactivation: the
	// copies a thief holds.
	cookie, err := authtest.GenerateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)
	bearer, err := authtest.GenerateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.DefaultAccessTokenTTL)
	require.NoError(t, err)
	require.True(t, adminPageReached(t, store, cookie))
	require.Equal(t, http.StatusOK, staffBearerStatus(t, store, bearer))

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	require.False(t, adminPageReached(t, store, cookie), "deactivation must end the cookie")
	require.Equal(t, http.StatusUnauthorized, staffBearerStatus(t, store, bearer), "deactivation must end the token")

	// The owner has a new laptop; an admin reactivates the account.
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, true))

	assert.False(t, adminPageReached(t, store, cookie),
		"a session cookie issued before the deactivation opens admin pages again after reactivation")
	assert.Equal(t, http.StatusUnauthorized, staffBearerStatus(t, store, bearer),
		"an access token issued before the deactivation works again after reactivation")
}

// TestRepromotion_DoesNotReviveDemotedAdminCookie: the README says changing a
// user's role ends their sessions the same way as deactivation. Demoting an
// admin and promoting them back must not revive the old admin cookie.
func TestRepromotion_DoesNotReviveDemotedAdminCookie(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	email := storetest.UniqueEmail(t)
	t.Cleanup(func() { storetest.CleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Demoted Then Promoted", email, "password123", model.RoleAdmin)
	require.NoError(t, err)
	cookie, err := authtest.GenerateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, authtest.TestSecret, auth.SessionLifetime)
	require.NoError(t, err)

	_, err = store.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleDriver)
	require.NoError(t, err)
	require.False(t, adminPageReached(t, store, cookie), "demotion must end the cookie")

	_, err = store.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleAdmin)
	require.NoError(t, err)

	assert.False(t, adminPageReached(t, store, cookie),
		"an admin cookie issued before the demotion opens admin pages again after re-promotion")
}
