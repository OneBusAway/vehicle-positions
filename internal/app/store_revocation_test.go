package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
	"github.com/OneBusAway/vehicle-positions/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStore_RevokeAndCheckToken(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRevocationTestUser(t, store)

	jti, err := newJTI()
	require.NoError(t, err)

	revoked, err := store.IsTokenRevoked(ctx, jti)
	require.NoError(t, err)
	require.False(t, revoked, "jti must not be revoked before RevokeToken runs")

	expiresAt := time.Now().Add(24 * time.Hour)
	require.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt))

	revoked, err = store.IsTokenRevoked(ctx, jti)
	require.NoError(t, err)
	assert.True(t, revoked)

	// Round-trip the stored row: expires_at is what a future cleanup job
	// will filter on, so a wrong value would silently break it.
	var gotUserID int64
	var gotExpiresAt, gotRevokedAt time.Time
	err = store.Pool().QueryRow(ctx,
		"SELECT user_id, expires_at, revoked_at FROM revoked_tokens WHERE jti = $1", jti,
	).Scan(&gotUserID, &gotExpiresAt, &gotRevokedAt)
	require.NoError(t, err)
	assert.Equal(t, userID, gotUserID)
	assert.WithinDuration(t, expiresAt, gotExpiresAt, time.Second)
	assert.WithinDuration(t, time.Now(), gotRevokedAt, time.Minute, "revoked_at defaults to NOW()")
}

func TestStore_IsTokenRevoked_Unknown(t *testing.T) {
	store := storetest.New(t)

	jti, err := newJTI()
	require.NoError(t, err)

	revoked, err := store.IsTokenRevoked(context.Background(), jti)
	assert.NoError(t, err, "an unknown jti is not an error, just not revoked")
	assert.False(t, revoked)
}

func TestStore_RevokeToken_Idempotent(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRevocationTestUser(t, store)

	jti, err := newJTI()
	require.NoError(t, err)

	expiresAt := time.Now().Add(24 * time.Hour)
	require.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt))
	assert.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt),
		"revoking the same jti twice must not error (ON CONFLICT DO NOTHING)")

	assert.Equal(t, 1, storetest.CountRevocationRows(t, store, jti), "the second revoke must not add a row")
}

func TestStore_RevokeToken_UnknownUserFK(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()

	jti, err := newJTI()
	require.NoError(t, err)

	// -1 can never be a users.id (the column is a positive-only sequence).
	err = store.RevokeToken(ctx, jti, -1, time.Now().Add(24*time.Hour))
	require.Error(t, err, "a revocation for a non-existent user must fail the foreign key")

	assert.Equal(t, 0, storetest.CountRevocationRows(t, store, jti), "the failed insert must leave no row behind")
}

// TestStore_RevokeToken_SurvivesUserDelete is the regression test for the
// review finding on #98: with ON DELETE CASCADE, hard-deleting a user (which
// DELETE /api/v1/admin/users/{id} does) dropped their revocation rows, and
// because nothing in the request path consults the users table, an already
// revoked token became valid again for the rest of its 24h life — with its
// original role claim, so a revoked admin token regained every admin route.
// The row must outlive the account; only the expiry-based cleanup job should
// ever remove it.
func TestStore_RevokeToken_SurvivesUserDelete(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	userID := storetest.InsertRevocationTestUser(t, store)

	jti, err := newJTI()
	require.NoError(t, err)
	require.NoError(t, store.RevokeToken(ctx, jti, userID, time.Now().Add(24*time.Hour)))
	require.Equal(t, 1, storetest.CountRevocationRows(t, store, jti))

	_, err = store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	require.NoError(t, err)

	assert.Equal(t, 1, storetest.CountRevocationRows(t, store, jti),
		"deleting the user must not remove the revocation row")

	revoked, err := store.IsTokenRevoked(ctx, jti)
	require.NoError(t, err)
	assert.True(t, revoked, "the token must stay revoked after its user is deleted")

	// ON DELETE SET NULL: the row survives with its owner forgotten.
	var ownerID *int64
	err = store.Pool().QueryRow(ctx, "SELECT user_id FROM revoked_tokens WHERE jti = $1", jti).Scan(&ownerID)
	require.NoError(t, err)
	assert.Nil(t, ownerID, "user_id must be NULLed, not carry a dangling id")
}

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
	token, err := generateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, testSecret, defaultAccessTokenTTL)
	require.NoError(t, err)

	_, err = store.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleDriver)
	require.NoError(t, err)

	t.Run("API", func(t *testing.T) {
		reached := false
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
		req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/users", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		requireAuth(testSecret, store)(requireAdmin(false)(next)).ServeHTTP(w, req)

		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, "invalid token", errorBody(t, w))
		assert.False(t, reached)
	})

	t.Run("admin UI", func(t *testing.T) {
		reached := false
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
		req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
		w := httptest.NewRecorder()
		requireAdminPage(testSecret, store, false)(next).ServeHTTP(w, req)

		assert.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, loginLocation(http.MethodGet, "/admin/users"), w.Header().Get("Location"))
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
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	requireAdminPage(testSecret, store, false)(next).ServeHTTP(httptest.NewRecorder(), req)
	return reached
}

// staffBearerStatus returns the status requireAuth answers a bearer token with.
func staffBearerStatus(t *testing.T, store *store.Store, token string) int {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(http.MethodGet, "/api/v1/vehicles", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	requireAuth(testSecret, store)(next).ServeHTTP(w, req)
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
	cookie, err := generateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, testSecret, sessionLifetime)
	require.NoError(t, err)
	bearer, err := generateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, testSecret, defaultAccessTokenTTL)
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
	cookie, err := generateJWT(&model.User{ID: user.ID, Email: user.Email, Role: model.RoleAdmin}, testSecret, sessionLifetime)
	require.NoError(t, err)

	_, err = store.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleDriver)
	require.NoError(t, err)
	require.False(t, adminPageReached(t, store, cookie), "demotion must end the cookie")

	_, err = store.UpdateUser(ctx, user.ID, user.Name, user.Email, model.RoleAdmin)
	require.NoError(t, err)

	assert.False(t, adminPageReached(t, store, cookie),
		"an admin cookie issued before the demotion opens admin pages again after re-promotion")
}

// TestTokenPruner_AgainstTheDatabase runs a pass as the server does: it deletes
// the refresh tokens that expired, and the revocations of tokens that expired a
// good while ago, not of one that just did.
func TestTokenPruner_AgainstTheDatabase(t *testing.T) {
	store := storetest.New(t)
	ctx := context.Background()
	storetest.ClearRefreshTokens(t, store)
	userID := storetest.InsertRevocationTestUser(t, store)
	now := time.Now()
	refresh := func(expiresAt time.Time) string {
		t.Helper()
		_, hash := storetest.NewStoredRefreshToken(t, store, userID, expiresAt)
		return hash
	}
	revoke := func(expiresAt time.Time) string {
		t.Helper()
		jti := storetest.UniqueJTI(t)
		require.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt))
		return jti
	}
	expiredRefresh, liveRefresh := refresh(now.Add(-time.Minute)), refresh(now.Add(time.Hour))
	longExpired, justExpired, live := revoke(now.Add(-2*time.Hour)), revoke(now.Add(-30*time.Minute)), revoke(now.Add(time.Minute))

	pruner := newUnstartedTokenPruner(store, time.Hour)
	pruner.prune(pruner.ctx)

	assert.Zero(t, storetest.CountRefreshRows(t, store, expiredRefresh))
	assert.Equal(t, 1, storetest.CountRefreshRows(t, store, liveRefresh))
	assert.Zero(t, storetest.CountRevocationRows(t, store, longExpired))
	assert.Equal(t, 1, storetest.CountRevocationRows(t, store, justExpired))
	assert.Equal(t, 1, storetest.CountRevocationRows(t, store, live))
}
