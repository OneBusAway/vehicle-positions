package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

func TestHandleLogin_RecordsLastSeen(t *testing.T) {
	t.Run("a successful sign-in", func(t *testing.T) {
		store := loginTestUser()
		w := postLogin(handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false), "driver@test.com", "password")
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, []int64{1}, store.seen)
	})

	for _, tc := range []struct {
		name     string
		store    func() *mockUserStore
		password string
	}{
		{"a wrong password", loginTestUser, "nope"},
		{"an unknown email", func() *mockUserStore { return &mockUserStore{err: store.ErrUserNotFound} }, "password"},
		{"a deactivated user", func() *mockUserStore { s := loginTestUser(); s.user.Active = false; return s }, "password"},
	} {
		t.Run(tc.name+" is not recorded", func(t *testing.T) {
			store := tc.store()
			w := postLogin(handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false), "driver@test.com", tc.password)
			require.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Empty(t, store.seen)
		})
	}

	t.Run("a rate-limited attempt is not recorded", func(t *testing.T) {
		store := loginTestUser()
		limiter := NewLoginRateLimiter()
		defer limiter.Stop()
		handler := handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, limiter, false)
		for range loginEmailLimit {
			require.Equal(t, http.StatusUnauthorized, postLogin(handler, "driver@test.com", "nope").Code)
		}
		require.Equal(t, http.StatusTooManyRequests, postLogin(handler, "driver@test.com", "password").Code)
		assert.Empty(t, store.seen)
	})

	t.Run("a sign-in that fails to issue its refresh token is not recorded", func(t *testing.T) {
		store := loginTestUser()
		tokens := newFakeRefreshTokens()
		tokens.createErr = errors.New("database is down")
		w := postLogin(handleLogin(store, tokens, noFailedSignIns{}, testSecret, testTTLs, nil, false), "driver@test.com", "password")
		require.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Empty(t, store.seen)
	})
}

// TestHandleLogin_SignsInWhenLastSeenFails: the stamp is a record for the
// Users page, so a failed write must not cost the driver their sign-in.
func TestHandleLogin_SignsInWhenLastSeenFails(t *testing.T) {
	store := loginTestUser()
	store.seenErr = errors.New("database is down")

	w := postLogin(handleLogin(store, newFakeRefreshTokens(), noFailedSignIns{}, testSecret, testTTLs, nil, false), "driver@test.com", "password")

	require.Equal(t, http.StatusOK, w.Code)
	resp := decodeTokens(t, w)
	assert.NotEmpty(t, resp.AccessToken)
	assert.NotEmpty(t, resp.RefreshToken)
	assert.Equal(t, []int64{1}, store.seen, "the write was tried")
}

func TestHandleRefresh_RecordsLastSeen(t *testing.T) {
	t.Run("a successful refresh, and not the same token spent again", func(t *testing.T) {
		f, token := refreshStoreWithUser(t)
		handler := handleRefreshToken(f, testSecret, testTTLs, nil, false)
		require.Equal(t, http.StatusOK, postRefresh(handler, token).Code)
		assert.Equal(t, []int64{42}, f.seen)

		require.Equal(t, http.StatusUnauthorized, postRefresh(handler, token).Code)
		assert.Equal(t, []int64{42}, f.seen)
	})

	t.Run("a deactivated user is not recorded", func(t *testing.T) {
		f, token := refreshStoreWithUser(t)
		f.user.Active = false
		require.Equal(t, http.StatusUnauthorized, postRefresh(handleRefreshToken(f, testSecret, testTTLs, nil, false), token).Code)
		assert.Empty(t, f.seen)
	})

	t.Run("an expired token is not recorded", func(t *testing.T) {
		f := newFakeRefreshTokens()
		f.user = &store.UserResponse{ID: 42, Email: "driver@test.com", Role: "driver", Active: true}
		token := storeRefreshToken(t, f, 42, time.Now().Add(-time.Minute))
		require.Equal(t, http.StatusUnauthorized, postRefresh(handleRefreshToken(f, testSecret, testTTLs, nil, false), token).Code)
		assert.Empty(t, f.seen)
	})

	t.Run("a rate-limited attempt is not recorded", func(t *testing.T) {
		f, token := refreshStoreWithUser(t)
		limiter := NewRefreshRateLimiter()
		defer limiter.Stop()
		handler := handleRefreshToken(f, testSecret, testTTLs, limiter, false)
		current := token
		for range refreshIPLimit {
			w := postRefresh(handler, current)
			require.Equal(t, http.StatusOK, w.Code)
			current = decodeTokens(t, w).RefreshToken
		}
		require.Len(t, f.seen, refreshIPLimit)

		require.Equal(t, http.StatusTooManyRequests, postRefresh(handler, current).Code)
		assert.Len(t, f.seen, refreshIPLimit)
	})
}

func TestHandleRefresh_RefreshesWhenLastSeenFails(t *testing.T) {
	f, token := refreshStoreWithUser(t)
	f.seenErr = errors.New("database is down")

	w := postRefresh(handleRefreshToken(f, testSecret, testTTLs, nil, false), token)

	require.Equal(t, http.StatusOK, w.Code)
	assert.NotEmpty(t, decodeTokens(t, w).RefreshToken)
	assert.Equal(t, []int64{42}, f.seen, "the write was tried")
}

func TestAdminLogin_RecordsLastSeen(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("password123"), store.BcryptCost)
	require.NoError(t, err)
	admin := &model.User{ID: 1, Email: "boss@test.com", PasswordHash: string(hash), Role: model.RoleAdmin, Active: true}
	driver := &model.User{ID: 2, Email: "drv@test.com", PasswordHash: string(hash), Role: model.RoleDriver, Active: true}
	inactive := &model.User{ID: 3, Email: "gone@test.com", PasswordHash: string(hash), Role: model.RoleAdmin, Active: false}

	// Each case gets its own admin UI, so its rate limiter starts empty.
	setup := func(t *testing.T) (*fakeUserFetcher, func(email, password string) *httptest.ResponseRecorder) {
		t.Helper()
		ui := newTestAdminUI(t)
		ui.stats = &fakeAdminStats{vehicles: 3, drivers: 2}
		users := &fakeUserFetcher{users: map[string]*model.User{admin.Email: admin, driver.Email: driver, inactive.Email: inactive}}
		ui.users = users
		mux := http.NewServeMux()
		registerAdminUI(mux, ui)
		return users, func(email, password string) *httptest.ResponseRecorder {
			form := url.Values{"email": {email}, "password": {password}}
			req := httptest.NewRequest(http.MethodPost, "/admin/login", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			return w
		}
	}

	t.Run("a successful sign-in", func(t *testing.T) {
		users, post := setup(t)
		require.Equal(t, http.StatusSeeOther, post(admin.Email, "password123").Code)
		assert.Equal(t, []int64{admin.ID}, users.seen)
	})

	for _, tc := range []struct {
		name, email, password string
		code                  int
	}{
		{"a wrong password", admin.Email, "nope", http.StatusUnauthorized},
		{"an unknown email", "ghost@test.com", "password123", http.StatusUnauthorized},
		{"a deactivated user", inactive.Email, "password123", http.StatusUnauthorized},
		{"a driver, who may not use the admin", driver.Email, "password123", http.StatusForbidden},
	} {
		t.Run(tc.name+" is not recorded", func(t *testing.T) {
			users, post := setup(t)
			require.Equal(t, tc.code, post(tc.email, tc.password).Code)
			assert.Empty(t, users.seen)
		})
	}

	t.Run("a rate-limited attempt is not recorded", func(t *testing.T) {
		users, post := setup(t)
		// Five failed sign-ins for one email fit in the limiter's window.
		for range 5 {
			require.Equal(t, http.StatusUnauthorized, post(admin.Email, "nope").Code)
		}
		require.Equal(t, http.StatusTooManyRequests, post(admin.Email, "password123").Code)
		assert.Empty(t, users.seen)
	})

	t.Run("a failed write still signs in", func(t *testing.T) {
		users, post := setup(t)
		users.seenErr = errors.New("database is down")
		w := post(admin.Email, "password123")
		require.Equal(t, http.StatusSeeOther, w.Code)
		require.NotEmpty(t, w.Result().Cookies())
		assert.Equal(t, sessionCookieName, w.Result().Cookies()[0].Name)
		assert.Equal(t, []int64{admin.ID}, users.seen, "the write was tried")
	})
}

func TestUsersPage_ShowsLastSeen(t *testing.T) {
	seen := time.Date(2026, 11, 19, 7, 5, 0, 0, time.UTC)
	users := seedUsers(2)
	users[0].LastSeenAt = &seen
	ui := newTestAdminUI(t)
	wireFakeUserStore(ui, newFakeUserStore(users...), newFakeAssignmentStore())
	mux := http.NewServeMux()
	registerAdminUI(mux, ui)

	body := getAdminPage(t, mux, "/admin/users")

	assert.Contains(t, body, "<th>Last seen</th>")
	assert.Contains(t, body, `<td class="num nowrap" data-label="Last seen">2026-11-19 07:05 UTC</td>`)
	assert.Contains(t, body, `<td class="num nowrap" data-label="Last seen"><span class="muted">never</span></td>`)
}
