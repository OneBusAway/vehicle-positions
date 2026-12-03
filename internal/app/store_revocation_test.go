package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// insertRevocationTestUser creates a user the revocation rows can reference
// and returns its ID. revoked_tokens.user_id is a foreign key, so every test
// here needs a real user row.
func insertRevocationTestUser(t *testing.T, store *Store) int64 {
	t.Helper()
	ctx := context.Background()
	email := uniqueEmail(t)
	t.Cleanup(func() { cleanupTestUsers(t, store, email) })

	var id int64
	err := store.Pool().QueryRow(ctx,
		`INSERT INTO users (name, email, password_hash, role) VALUES ($1, $2, $3, $4) RETURNING id`,
		"Revocation Test User",
		email,
		"$2a$10$92IXUNpkjO0rOQ5byMi.Ye4oKoEa3Ro9llC/.og/at2.uheWG/igi",
		"driver",
	).Scan(&id)
	require.NoError(t, err)
	require.NotZero(t, id)
	return id
}

// countRevocationRows returns how many revocation rows exist for a jti.
func countRevocationRows(t *testing.T, store *Store, jti string) int {
	t.Helper()
	var n int
	err := store.Pool().QueryRow(context.Background(),
		"SELECT COUNT(*) FROM revoked_tokens WHERE jti = $1", jti).Scan(&n)
	require.NoError(t, err)
	return n
}

func TestStore_RevokeAndCheckToken(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	userID := insertRevocationTestUser(t, store)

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
	store := newTestStore(t)

	jti, err := newJTI()
	require.NoError(t, err)

	revoked, err := store.IsTokenRevoked(context.Background(), jti)
	assert.NoError(t, err, "an unknown jti is not an error, just not revoked")
	assert.False(t, revoked)
}

func TestStore_RevokeToken_Idempotent(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	userID := insertRevocationTestUser(t, store)

	jti, err := newJTI()
	require.NoError(t, err)

	expiresAt := time.Now().Add(24 * time.Hour)
	require.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt))
	assert.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt),
		"revoking the same jti twice must not error (ON CONFLICT DO NOTHING)")

	assert.Equal(t, 1, countRevocationRows(t, store, jti), "the second revoke must not add a row")
}

func TestStore_RevokeToken_UnknownUserFK(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	jti, err := newJTI()
	require.NoError(t, err)

	// -1 can never be a users.id (the column is a positive-only sequence).
	err = store.RevokeToken(ctx, jti, -1, time.Now().Add(24*time.Hour))
	require.Error(t, err, "a revocation for a non-existent user must fail the foreign key")

	assert.Equal(t, 0, countRevocationRows(t, store, jti), "the failed insert must leave no row behind")
}

func TestStore_RevokeToken_EmptyJtiRejected(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	userID := insertRevocationTestUser(t, store)

	err := store.RevokeToken(ctx, "", userID, time.Now().Add(24*time.Hour))
	assert.Error(t, err, "the CHECK (jti != '') constraint must reject an empty jti")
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
	store := newTestStore(t)
	ctx := context.Background()
	userID := insertRevocationTestUser(t, store)

	jti, err := newJTI()
	require.NoError(t, err)
	require.NoError(t, store.RevokeToken(ctx, jti, userID, time.Now().Add(24*time.Hour)))
	require.Equal(t, 1, countRevocationRows(t, store, jti))

	_, err = store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", userID)
	require.NoError(t, err)

	assert.Equal(t, 1, countRevocationRows(t, store, jti),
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

func TestStore_IsUserActiveInRole(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	user, err := store.CreateUser(ctx, "Active Check", "active-check@test.com", "$2a$10$dummyhash000000000000000000000000000000000000000000", "driver")
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.DeleteUser(context.Background(), user.ID) })

	active, err := store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, time.Now())
	require.NoError(t, err)
	assert.True(t, active)

	active, err = store.IsUserActiveInRole(ctx, user.ID, model.RoleAdmin, time.Now())
	require.NoError(t, err)
	assert.False(t, active, "a role the user does not hold")

	_, err = store.Pool().Exec(ctx, "UPDATE users SET active = false WHERE id = $1", user.ID)
	require.NoError(t, err)
	active, err = store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, time.Now())
	require.NoError(t, err)
	assert.False(t, active, "deactivated")

	require.NoError(t, store.DeleteUser(ctx, user.ID))
	active, err = store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, time.Now())
	require.NoError(t, err)
	assert.False(t, active, "deleted")
}

// TestDemotedAdmin_LosesAdminAccessAtOnce: an admin demoted to driver keeps
// the token issued while they were an admin, and it must stop opening admin
// routes and admin pages now, not when it expires up to a day later.
func TestDemotedAdmin_LosesAdminAccessAtOnce(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	email := uniqueEmail(t)
	t.Cleanup(func() { cleanupTestUsers(t, store, email) })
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
func adminPageReached(t *testing.T, store *Store, token string) bool {
	t.Helper()
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true })
	req := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: token})
	requireAdminPage(testSecret, store, false)(next).ServeHTTP(httptest.NewRecorder(), req)
	return reached
}

// staffBearerStatus returns the status requireAuth answers a bearer token with.
func staffBearerStatus(t *testing.T, store *Store, token string) int {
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
	store := newTestStore(t)
	ctx := context.Background()

	email := uniqueEmail(t)
	t.Cleanup(func() { cleanupTestUsers(t, store, email) })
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
	store := newTestStore(t)
	ctx := context.Background()

	email := uniqueEmail(t)
	t.Cleanup(func() { cleanupTestUsers(t, store, email) })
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

// sessionsValidAfter reads the user's sessions_valid_after, nil while nothing
// has ended their tokens.
func sessionsValidAfter(t *testing.T, store *Store, userID int64) *time.Time {
	t.Helper()
	var at *time.Time
	require.NoError(t, store.Pool().QueryRow(context.Background(),
		"SELECT sessions_valid_after FROM users WHERE id = $1", userID).Scan(&at))
	return at
}

// TestStore_SessionsValidAfter pins what moves sessions_valid_after, and how
// IsUserActiveInRole compares a token's issue time with it.
func TestStore_SessionsValidAfter(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	email := uniqueEmail(t)
	t.Cleanup(func() { cleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Sessions Valid After", email, "password123", model.RoleDriver)
	require.NoError(t, err)
	require.Nil(t, sessionsValidAfter(t, store, user.ID), "nothing has ended a new user's tokens")

	_, err = store.UpdateUser(ctx, user.ID, "Renamed Driver", email, model.RoleDriver)
	require.NoError(t, err)
	assert.Nil(t, sessionsValidAfter(t, store, user.ID), "an edit that keeps the role must not end the user's tokens")

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	deactivatedAt := sessionsValidAfter(t, store, user.ID)
	require.NotNil(t, deactivatedAt, "deactivation ends the user's tokens")

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, true))
	reactivated := sessionsValidAfter(t, store, user.ID)
	require.NotNil(t, reactivated)
	assert.True(t, reactivated.Equal(*deactivatedAt), "reactivation must leave it where deactivation put it")

	for _, tc := range []struct {
		name     string
		issuedAt time.Time
		want     bool
	}{
		{"issued a second before the deactivation", deactivatedAt.Add(-time.Second), false},
		{"issued at the instant of the deactivation", *deactivatedAt, false},
		{"issued a second after the deactivation", deactivatedAt.Add(time.Second), true},
	} {
		ok, err := store.IsUserActiveInRole(ctx, user.ID, model.RoleDriver, tc.issuedAt)
		require.NoError(t, err)
		assert.Equal(t, tc.want, ok, tc.name)
	}

	_, err = store.UpdateUser(ctx, user.ID, "Renamed Driver", email, model.RoleAdmin)
	require.NoError(t, err)
	promotedAt := sessionsValidAfter(t, store, user.ID)
	require.NotNil(t, promotedAt)
	assert.True(t, promotedAt.After(*deactivatedAt), "a role change ends the tokens issued before it")
}

// TestStore_PruneExpiredRevocations: only the revocations whose token expired
// before the cutoff go, whoever signed out, and whether or not the account is
// still there.
func TestStore_PruneExpiredRevocations(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	_, err := store.Pool().Exec(ctx, "DELETE FROM revoked_tokens")
	require.NoError(t, err)
	userID, deletedID := insertRevocationTestUser(t, store), insertRevocationTestUser(t, store)

	// Postgres keeps microseconds, so a cutoff with more would fall after the row
	// that is meant to be at it.
	cutoff := time.Now().Truncate(time.Microsecond)
	revoke := func(id int64, expiresAt time.Time) string {
		t.Helper()
		jti := uniqueJTI(t)
		require.NoError(t, store.RevokeToken(ctx, jti, id, expiresAt))
		return jti
	}
	longPast, before := revoke(userID, cutoff.Add(-30*24*time.Hour)), revoke(userID, cutoff.Add(-time.Microsecond))
	at, after := revoke(userID, cutoff), revoke(userID, cutoff.Add(time.Microsecond))
	orphan, liveOrphan := revoke(deletedID, cutoff.Add(-time.Hour)), revoke(deletedID, cutoff.Add(time.Hour))
	_, err = store.Pool().Exec(ctx, "DELETE FROM users WHERE id = $1", deletedID)
	require.NoError(t, err)

	deleted, err := store.PruneExpiredRevocations(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, int64(3), deleted)
	for _, jti := range []string{longPast, before, orphan} {
		assert.Zero(t, countRevocationRows(t, store, jti))
	}
	for _, jti := range []string{at, after, liveOrphan} {
		revoked, err := store.IsTokenRevoked(ctx, jti)
		require.NoError(t, err)
		assert.True(t, revoked, "a revocation that may still be needed")
	}

	deleted, err = store.PruneExpiredRevocations(ctx, cutoff)
	require.NoError(t, err)
	assert.Zero(t, deleted, "nothing left to delete is not an error")
}

// TestTokenPruner_AgainstTheDatabase runs a pass as the server does: it deletes
// the refresh tokens that expired, and the revocations of tokens that expired a
// good while ago, not of one that just did.
func TestTokenPruner_AgainstTheDatabase(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	clearRefreshTokens(t, store)
	userID := insertRevocationTestUser(t, store)
	now := time.Now()
	refresh := func(expiresAt time.Time) string {
		t.Helper()
		_, hash := newStoredRefreshToken(t, store, userID, expiresAt)
		return hash
	}
	revoke := func(expiresAt time.Time) string {
		t.Helper()
		jti := uniqueJTI(t)
		require.NoError(t, store.RevokeToken(ctx, jti, userID, expiresAt))
		return jti
	}
	expiredRefresh, liveRefresh := refresh(now.Add(-time.Minute)), refresh(now.Add(time.Hour))
	longExpired, justExpired, live := revoke(now.Add(-2*time.Hour)), revoke(now.Add(-30*time.Minute)), revoke(now.Add(time.Minute))

	pruner := newUnstartedTokenPruner(store, time.Hour)
	pruner.prune(pruner.ctx)

	assert.Zero(t, countRefreshRows(t, store, expiredRefresh))
	assert.Equal(t, 1, countRefreshRows(t, store, liveRefresh))
	assert.Zero(t, countRevocationRows(t, store, longExpired))
	assert.Equal(t, 1, countRevocationRows(t, store, justExpired))
	assert.Equal(t, 1, countRevocationRows(t, store, live))
}

// TestStore_SessionsEndByTheStoresClock: a deactivation and a role change end
// the account's sign-ins at the time the store's clock gives, the one tokens are
// issued by, not the database's. They never move that end earlier.
func TestStore_SessionsEndByTheStoresClock(t *testing.T) {
	store := newTestStore(t)
	ctx := asTestAdmin()
	email := uniqueEmail(t)
	t.Cleanup(func() { cleanupTestUsers(t, store, email) })
	user, err := store.CreateUser(ctx, "Store Clock", email, "password123", model.RoleDriver)
	require.NoError(t, err)
	// Far off the database's clock, and in microseconds, as Postgres keeps it.
	at := time.Now().Add(37 * time.Minute).Truncate(time.Microsecond)
	store.clock = func() time.Time { return at }
	t.Cleanup(func() { store.clock = nil })
	ended := func() time.Time {
		t.Helper()
		got := sessionsValidAfter(t, store, user.ID)
		require.NotNil(t, got)
		return *got
	}

	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	assert.True(t, ended().Equal(at), "deactivated at %s, not %s", ended(), at)
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, true))

	at = at.Add(time.Second)
	_, err = store.UpdateUser(ctx, user.ID, "Store Clock", email, model.RoleAdmin)
	require.NoError(t, err)
	assert.True(t, ended().Equal(at), "role changed at %s, not %s", ended(), at)

	latest := at
	at = at.Add(-time.Hour)
	_, err = store.UpdateUser(ctx, user.ID, "Store Clock", email, model.RoleDriver)
	require.NoError(t, err)
	require.NoError(t, store.SetUserActiveAndRevokeSessions(ctx, user.ID, false))
	assert.True(t, ended().Equal(latest), "a clock set back must not end sign-ins earlier: %s", ended())
}
